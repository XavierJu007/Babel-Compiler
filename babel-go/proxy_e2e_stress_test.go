package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var stressReqTagRE = regexp.MustCompile(`REQTAG_W\d+|REQTAG_CB\d+|REQTAG_LOCALFAST|REQTAG_PROBE`)

func extractStressReqTag(s string) string {
	return stressReqTagRE.FindString(s)
}

func assertNoForeignStressReqTag(t *testing.T, body, expectedTag string) {
	t.Helper()
	if !strings.Contains(body, expectedTag) {
		t.Fatalf("response missing expected tag %s; body=%q", expectedTag, body)
	}
	for _, found := range stressReqTagRE.FindAllString(body, -1) {
		if found != expectedTag {
			t.Fatalf("cross-request bleed detected: expected only %s, also found %s in body=%q", expectedTag, found, body)
		}
	}
}

func makeStressLargeGoToolOutput(tag string, funcs int) string {
	var b strings.Builder
	b.WriteString("package stresspkg\n\n// " + tag + "\n")
	for i := 0; i < funcs; i++ {
		fmt.Fprintf(&b, "%4d | func processBatch%d(ctx string, item int) error {\n", i*4+1, i)
		fmt.Fprintf(&b, "%4d | \tif item < 0 { return nil }\n", i*4+2)
		fmt.Fprintf(&b, "%4d | \t// verbose diagnostic trace line for batch %d in %s\n", i*4+3, i, tag)
		fmt.Fprintf(&b, "%4d | \treturn nil\n%4d | }\n", i*4+4, i*4+5)
	}
	return b.String()
}

func makeStressRedundantProse(tag string) string {
	return fmt.Sprintf(
		"In order to carefully verify the operational configuration for %s, please note that you should always preserve every exact repository policy, validate all schema constraints thoroughly, and check the final output carefully without omitting any required diagnostic details.",
		tag,
	)
}

// Scenario 1: Concurrent multi-protocol burst (N >= 24) across OpenAI Chat,
// OpenAI Responses, Anthropic Messages, and Gemini generate/streamGenerateContent,
// mixing SSE streaming + non-streaming JSON + local_fast + tool_result_distill +
// cache_control/prompt_cache_key/cachedContent.
func TestProxyE2EStressMultiProtocolConcurrentBurst(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxySkipCacheControl = true
	proxyLocalFastPath = true
	proxyCompressToolResults = true
	proxyToolResultDistill = "aggressive"
	proxyToolResultKeepRecent = 1
	proxyMinRunes = 35
	proxySkipNonProse = true
	proxyAsyncWarmup = false
	proxyPolicyMu.Unlock()

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad compiler request", http.StatusBadRequest)
			return
		}
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		orig := ""
		if len(body.Messages) > 1 {
			orig = decodeCompilerInput(t, body.Messages[1].Content).Original
		}
		tag := extractStressReqTag(orig)
		if tag == "" {
			tag = "REQTAG_GENERIC"
		}
		writeModelContent(w, fmt.Sprintf("Verify %s policy & schema concisely.", tag))
	}))
	defer compilerSrv.Close()

	var (
		capturedMu       sync.Mutex
		capturedPayloads = make(map[string]map[string]any)
	)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			http.Error(w, "invalid json forwarded to upstream", http.StatusBadRequest)
			return
		}
		tag := extractStressReqTag(string(raw))
		if tag == "" {
			http.Error(w, "missing stress tag", http.StatusBadRequest)
			return
		}
		capturedMu.Lock()
		capturedPayloads[tag] = doc
		capturedMu.Unlock()

		isStream, _ := doc["stream"].(bool)
		if isGeminiStreamGeneratePath(r.URL.Path) {
			isStream = true
		}

		switch {
		case r.URL.Path == "/v1/chat/completions":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "data: {\"id\":\"chat-%s\",\"choices\":[{\"delta\":{\"content\":\"chunk1 %s \"}}]}\n\n", tag, tag)
				if fl != nil {
					fl.Flush()
				}
				_, _ = fmt.Fprintf(w, "data: {\"id\":\"chat-%s\",\"choices\":[{\"delta\":{\"content\":\"chunk2 %s\"}}],\"usage\":{\"prompt_tokens\":40}}\n\n", tag, tag)
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"chat-%s","choices":[{"message":{"role":"assistant","content":"ok %s"}}],"usage":{"prompt_tokens":40}}`, tag, tag)

		case r.URL.Path == "/v1/responses":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"%s\"}\n\n", tag)
				if fl != nil {
					fl.Flush()
				}
				_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-%s\",\"usage\":{\"input_tokens\":45}}}\n\n", tag)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"resp-%s","output_text":"ok %s","usage":{"input_tokens":45}}`, tag, tag)

		case r.URL.Path == "/v1/messages":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-%s\",\"usage\":{\"input_tokens\":50}}}\n\n", tag)
				if fl != nil {
					fl.Flush()
				}
				_, _ = fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"%s\"}}\n\n", tag)
				_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"msg-%s","type":"message","content":[{"type":"text","text":"ok %s"}],"usage":{"input_tokens":50}}`, tag, tag)

		case isGeminiGeneratePath(r.URL.Path):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"part1 %s\"}]}}]}\n\n", tag)
				if fl != nil {
					fl.Flush()
				}
				_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"part2 %s\"}]}}],\"usageMetadata\":{\"promptTokenCount\":55}}\n\n", tag)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok %s"}]}}],"usageMetadata":{"promptTokenCount":55}}`, tag)

		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "stress",
		Profiles: map[string]Profile{
			"stress": {
				Name:              "stress",
				APIKey:            "comp-key",
				BaseURL:           compilerSrv.URL,
				Model:             "stress-compiler",
				TokenEncoding:     "estimate",
				UpstreamOpenAI:    upstreamSrv.URL + "/v1",
				UpstreamAnthropic: upstreamSrv.URL,
				UpstreamGemini:    upstreamSrv.URL,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	proxySrv := httptest.NewServer(newServerMux())
	defer proxySrv.Close()

	type burstCase struct {
		tag             string
		methodPath      string
		headers         map[string]string
		stream          bool
		cacheProtected  bool
		protectedPrefix string
		hasDistill      bool
		body            map[string]any
	}

	const totalWorkers = 32
	cases := make([]burstCase, 0, totalWorkers)
	for i := 0; i < totalWorkers; i++ {
		tag := fmt.Sprintf("REQTAG_W%02d", i)
		stream := i%2 == 0
		cacheProt := i%4 == 1
		proto := i % 4
		toolCodeOld := makeStressLargeGoToolOutput(tag+"_OLD", 30)
		toolCodeRecent := makeStressLargeGoToolOutput(tag+"_RECENT", 30)
		prose := makeStressRedundantProse(tag)

		switch proto {
		case 0: // OpenAI Chat
			msgs := []any{
				map[string]any{"role": "system", "content": prose},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c_old", "type": "function"}}},
				map[string]any{"role": "tool", "tool_call_id": "c_old", "content": toolCodeOld},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c_rec", "type": "function"}}},
				map[string]any{"role": "tool", "tool_call_id": "c_rec", "content": toolCodeRecent},
				map[string]any{"role": "user", "content": "Summarize " + tag},
			}
			payload := map[string]any{
				"model":    "gpt-4o",
				"stream":   stream,
				"messages": msgs,
				"tools": []any{
					map[string]any{
						"type": "function",
						"function": map[string]any{
							"name":        "inspect_batch",
							"description": "Inspect batch items.",
							"parameters": map[string]any{
								"type":  "object",
								"title": "",
								"properties": map[string]any{
									"dry": map[string]any{"type": "boolean", "examples": []any{}},
								},
								"required":             []any{},
								"additionalProperties": false,
							},
						},
					},
				},
			}
			if cacheProt {
				payload["prompt_cache_key"] = "sticky-" + tag
			}
			cases = append(cases, burstCase{
				tag:             tag,
				methodPath:      "/v1/chat/completions",
				headers:         map[string]string{"Authorization": "Bearer oa-" + tag},
				stream:          stream,
				cacheProtected:  cacheProt,
				protectedPrefix: prose,
				hasDistill:      !cacheProt,
				body:            payload,
			})

		case 1: // OpenAI Responses
			input := []any{
				map[string]any{"type": "function_call", "call_id": "rc_old", "name": "read_file"},
				map[string]any{"type": "function_call_output", "call_id": "rc_old", "output": toolCodeOld},
				map[string]any{"type": "function_call", "call_id": "rc_rec", "name": "read_file"},
				map[string]any{"type": "function_call_output", "call_id": "rc_rec", "output": toolCodeRecent},
				map[string]any{"role": "user", "content": "Analyze " + tag},
			}
			payload := map[string]any{
				"model":        "gpt-5",
				"stream":       stream,
				"instructions": prose,
				"input":        input,
			}
			if cacheProt {
				payload["prompt_cache_key"] = "resp-sticky-" + tag
			}
			cases = append(cases, burstCase{
				tag:             tag,
				methodPath:      "/v1/responses",
				headers:         map[string]string{"Authorization": "Bearer resp-" + tag},
				stream:          stream,
				cacheProtected:  cacheProt,
				protectedPrefix: prose,
				hasDistill:      !cacheProt,
				body:            payload,
			})

		case 2: // Anthropic Messages
			sysBlock := map[string]any{"type": "text", "text": prose}
			if cacheProt {
				sysBlock["cache_control"] = map[string]any{"type": "ephemeral"}
			}
			msgs := []any{
				map[string]any{
					"role": "assistant",
					"content": []any{
						map[string]any{"type": "tool_use", "id": "tu_old", "name": "read_file", "input": map[string]any{}},
					},
				},
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "tool_result", "tool_use_id": "tu_old", "content": toolCodeOld},
					},
				},
				map[string]any{
					"role": "assistant",
					"content": []any{
						map[string]any{"type": "tool_use", "id": "tu_rec", "name": "read_file", "input": map[string]any{}},
					},
				},
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "tool_result", "tool_use_id": "tu_rec", "content": toolCodeRecent},
					},
				},
				map[string]any{"role": "user", "content": "Report " + tag},
			}
			payload := map[string]any{
				"model":      "claude-sonnet-4",
				"max_tokens": 128,
				"stream":     stream,
				"system":     []any{sysBlock},
				"messages":   msgs,
			}
			cases = append(cases, burstCase{
				tag:             tag,
				methodPath:      "/v1/messages",
				headers:         map[string]string{"x-api-key": "anth-" + tag},
				stream:          stream,
				cacheProtected:  cacheProt,
				protectedPrefix: prose,
				hasDistill:      true, // system[0] cache_control protects system[0] & tools, later messages still distill
				body:            payload,
			})

		case 3: // Gemini generateContent / streamGenerateContent
			path := "/v1beta/models/gemini-2.5-flash:generateContent"
			if stream {
				path = "/v1beta/models/gemini-2.5-flash:streamGenerateContent"
			}
			payload := map[string]any{
				"systemInstruction": map[string]any{
					"parts": []any{map[string]any{"text": prose}},
				},
				"contents": []any{
					map[string]any{
						"role": "model",
						"parts": []any{
							map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{}}},
						},
					},
					map[string]any{
						"role": "user",
						"parts": []any{
							map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": toolCodeOld}}},
						},
					},
					map[string]any{
						"role": "model",
						"parts": []any{
							map[string]any{"functionCall": map[string]any{"name": "read_file", "args": map[string]any{}}},
						},
					},
					map[string]any{
						"role": "user",
						"parts": []any{
							map[string]any{"functionResponse": map[string]any{"name": "read_file", "response": map[string]any{"output": toolCodeRecent}}},
						},
					},
					map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Check " + tag}}},
				},
			}
			if cacheProt {
				payload["cachedContent"] = "cachedContents/prefix-" + tag
			}
			cases = append(cases, burstCase{
				tag:             tag,
				methodPath:      path,
				headers:         map[string]string{"x-goog-api-key": "gem-" + tag},
				stream:          stream,
				cacheProtected:  cacheProt,
				protectedPrefix: prose,
				hasDistill:      !cacheProt,
				body:            payload,
			})
		}
	}

	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 64,
		},
	}
	defer client.CloseIdleConnections()

	startGate := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan string, totalWorkers)

	for _, tc := range cases {
		wg.Add(1)
		go func(c burstCase) {
			defer wg.Done()
			rawBody, err := json.Marshal(c.body)
			if err != nil {
				errs <- fmt.Sprintf("%s marshal: %v", c.tag, err)
				return
			}
			<-startGate

			req, err := http.NewRequest(http.MethodPost, proxySrv.URL+c.methodPath, bytes.NewReader(rawBody))
			if err != nil {
				errs <- fmt.Sprintf("%s newreq: %v", c.tag, err)
				return
			}
			req.Header.Set("Content-Type", "application/json")
			for k, v := range c.headers {
				req.Header.Set(k, v)
			}
			resp, err := client.Do(req)
			if err != nil {
				errs <- fmt.Sprintf("%s do: %v", c.tag, err)
				return
			}
			respBytes, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr != nil {
				errs <- fmt.Sprintf("%s read: %v", c.tag, readErr)
				return
			}
			if resp.StatusCode != http.StatusOK {
				errs <- fmt.Sprintf("%s status=%d body=%s", c.tag, resp.StatusCode, string(respBytes))
				return
			}
			bodyStr := string(respBytes)
			if !strings.Contains(bodyStr, c.tag) {
				errs <- fmt.Sprintf("%s missing own tag in response: %q", c.tag, bodyStr)
				return
			}
			for _, found := range stressReqTagRE.FindAllString(bodyStr, -1) {
				if found != c.tag {
					errs <- fmt.Sprintf("%s cross-request bleed: found %s in %q", c.tag, found, bodyStr)
					return
				}
			}
			if c.stream {
				if !strings.Contains(bodyStr, "data:") {
					errs <- fmt.Sprintf("%s expected SSE data lines, got %q", c.tag, bodyStr)
					return
				}
			} else {
				var parsed map[string]any
				if err := json.Unmarshal(respBytes, &parsed); err != nil {
					errs <- fmt.Sprintf("%s invalid JSON response: %v body=%q", c.tag, err, bodyStr)
					return
				}
			}
			if c.hasDistill && resp.Header.Get("X-Babel-Status") != "adopted" {
				errs <- fmt.Sprintf("%s expected X-Babel-Status=adopted, got %q", c.tag, resp.Header.Get("X-Babel-Status"))
				return
			}
		}(tc)
	}

	close(startGate)
	wg.Wait()
	close(errs)
	for errMsg := range errs {
		t.Fatal(errMsg)
	}

	capturedMu.Lock()
	defer capturedMu.Unlock()
	if len(capturedPayloads) != totalWorkers {
		t.Fatalf("expected %d upstream payloads, got %d", totalWorkers, len(capturedPayloads))
	}
	for _, tc := range cases {
		doc, ok := capturedPayloads[tc.tag]
		if !ok {
			t.Fatalf("missing upstream payload for %s", tc.tag)
		}
		rawDoc, _ := json.Marshal(doc)
		assertNoForeignStressReqTag(t, string(rawDoc), tc.tag)

		if tc.cacheProtected {
			if !strings.Contains(string(rawDoc), tc.protectedPrefix) {
				t.Fatalf("%s cache-protected prefix was mutated before upstream", tc.tag)
			}
			if tc.methodPath == "/v1/chat/completions" && !strings.Contains(string(rawDoc), `"required":[]`) {
				t.Fatalf("%s cache-protected tool schema was unexpectedly mutated", tc.tag)
			}
		} else if tc.methodPath == "/v1/chat/completions" {
			// Verify local_fast schema pruning compacted unprotected empty required/title/examples
			// while preserving semantic additionalProperties:false.
			if strings.Contains(string(rawDoc), `"required":[]`) || !strings.Contains(string(rawDoc), `"additionalProperties":false`) {
				t.Fatalf("%s expected local_fast tool schema pruning on unprotected OpenAI Chat request: %s", tc.tag, string(rawDoc))
			}
		}
		if tc.hasDistill {
			if !strings.Contains(string(rawDoc), "[omitted ") {
				t.Fatalf("%s expected old tool_result distilled with [omitted ...]", tc.tag)
			}
			if !strings.Contains(string(rawDoc), "func processBatch29(") {
				t.Fatalf("%s recent tool_result was unexpectedly altered", tc.tag)
			}
		}
	}

	drainAsyncLogRedaction(2 * time.Second)
	sharedProxyOutboundTransport.CloseIdleConnections()
}

// Scenario 2: Fault & disconnect chaos (429, 502, mid-stream reset, client
// context.WithCancel abort mid-stream) + zero double-counted upstream_error_total +
// no leaked goroutines.
func TestProxyE2EStressFaultDisconnectChaosAndGoroutineLeak(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxyAsyncWarmup = false
	proxyLocalFastPath = false
	proxyPolicyMu.Unlock()

	var upstreamCtxCanceled atomic.Int32

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.Header.Get("X-Chaos-Mode") {
		case "429":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"rate limit exceeded"}}`)
		case "502":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"error":{"message":"bad gateway"}}`)
		case "mid-stream-reset":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"part1\"}}]}\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
		case "hang-until-cancel":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"chunk1\"}}]}\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
				upstreamCtxCanceled.Add(1)
			case <-time.After(3 * time.Second):
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10}}`)
		}
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "chaos",
		Profiles: map[string]Profile{
			"chaos": {
				Name:           "chaos",
				APIKey:         "comp-key",
				BaseURL:        upstreamSrv.URL,
				UpstreamOpenAI: upstreamSrv.URL + "/v1",
				Model:          "m",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	proxySrv := httptest.NewServer(newServerMux())
	defer proxySrv.Close()

	newChaosClient := func() *http.Client {
		return &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				DisableKeepAlives: true,
			},
		}
	}

	sendJSON := func(ctx context.Context, mode string, stream bool) (*http.Response, error) {
		body, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"stream":   stream,
			"messages": []any{map[string]any{"role": "user", "content": "hello"}},
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, proxySrv.URL+"/v1/chat/completions", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		req.Header.Set("X-Chaos-Mode", mode)
		return newChaosClient().Do(req)
	}

	// Warm up once so transport/runtime one-shot state settles before baseline measurement.
	warmResp, err := sendJSON(context.Background(), "ok", false)
	if err != nil {
		t.Fatalf("warmup request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, warmResp.Body)
	_ = warmResp.Body.Close()
	sharedProxyOutboundTransport.CloseIdleConnections()
	proxySrv.CloseClientConnections()
	upstreamSrv.CloseClientConnections()
	time.Sleep(50 * time.Millisecond)
	runtime.GC()
	baselineGoroutines := runtime.NumGoroutine()

	// 1. Upstream HTTP 429: clean passthrough, exact +1 upstream_error_total, CB stays CLOSED.
	beforeErr := proxyMetrics.upstreamErrorTotal.Load()
	resp429, err := sendJSON(context.Background(), "429", false)
	if err != nil {
		t.Fatalf("429 request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp429.Body)
	_ = resp429.Body.Close()
	if resp429.StatusCode != http.StatusTooManyRequests || resp429.Header.Get("X-Babel-Status") != "upstream_error" {
		t.Fatalf("unexpected 429 response: code=%d status=%q", resp429.StatusCode, resp429.Header.Get("X-Babel-Status"))
	}
	if delta := proxyMetrics.upstreamErrorTotal.Load() - beforeErr; delta != 1 {
		t.Fatalf("429 expected upstream_error_total delta == 1, got %d", delta)
	}
	if st := compilerCB.Status(); st["state"] != "CLOSED" {
		t.Fatalf("upstream 429 must not trip compilerCB, got %+v", st)
	}

	// 2. Upstream HTTP 502: clean passthrough, exact +1 upstream_error_total.
	beforeErr = proxyMetrics.upstreamErrorTotal.Load()
	resp502, err := sendJSON(context.Background(), "502", false)
	if err != nil {
		t.Fatalf("502 request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp502.Body)
	_ = resp502.Body.Close()
	if resp502.StatusCode != http.StatusBadGateway || resp502.Header.Get("X-Babel-Status") != "upstream_error" {
		t.Fatalf("unexpected 502 response: code=%d status=%q", resp502.StatusCode, resp502.Header.Get("X-Babel-Status"))
	}
	if delta := proxyMetrics.upstreamErrorTotal.Load() - beforeErr; delta != 1 {
		t.Fatalf("502 expected upstream_error_total delta == 1, got %d", delta)
	}

	// 3. Upstream mid-stream abrupt connection reset during SSE:
	// proxy must abort downstream cleanly and increment upstream_error_total by exactly 1.
	beforeErr = proxyMetrics.upstreamErrorTotal.Load()
	respReset, err := sendJSON(context.Background(), "mid-stream-reset", true)
	if err != nil {
		t.Fatalf("mid-stream-reset headers failed: %v", err)
	}
	resetBytes, resetReadErr := io.ReadAll(respReset.Body)
	_ = respReset.Body.Close()
	if resetReadErr == nil {
		t.Fatalf("expected read error on abrupt mid-stream SSE reset, got nil (body=%q)", string(resetBytes))
	}
	if !strings.Contains(string(resetBytes), "part1") {
		t.Fatalf("expected first SSE chunk before reset, got %q", string(resetBytes))
	}
	if delta := proxyMetrics.upstreamErrorTotal.Load() - beforeErr; delta != 1 {
		t.Fatalf("mid-stream reset expected upstream_error_total delta == 1, got %d", delta)
	}

	// 4. Client context.WithCancel abort mid-stream:
	// upstream context must cancel promptly, and upstream_error_total must NOT increment.
	beforeErr = proxyMetrics.upstreamErrorTotal.Load()
	beforeCancels := upstreamCtxCanceled.Load()
	cancelCtx, cancel := context.WithCancel(context.Background())
	respCancel, err := sendJSON(cancelCtx, "hang-until-cancel", true)
	if err != nil {
		cancel()
		t.Fatalf("hang-until-cancel headers failed: %v", err)
	}
	reader := bufio.NewReader(respCancel.Body)
	line, lineErr := reader.ReadString('\n')
	if lineErr != nil || !strings.Contains(line, "chunk1") {
		cancel()
		_ = respCancel.Body.Close()
		t.Fatalf("expected first SSE chunk before cancel, got line=%q err=%v", line, lineErr)
	}
	cancel()
	_, tailErr := io.ReadAll(reader)
	_ = respCancel.Body.Close()
	if tailErr == nil || !errors.Is(tailErr, context.Canceled) {
		// Depending on transport timing, closing the body/conn on cancel can surface context.Canceled or unexpected EOF.
		if tailErr == nil {
			t.Fatalf("expected error after client context cancel, got nil")
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for upstreamCtxCanceled.Load() == beforeCancels && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if upstreamCtxCanceled.Load() == beforeCancels {
		t.Fatalf("upstream request context was not canceled after client abort")
	}
	if delta := proxyMetrics.upstreamErrorTotal.Load() - beforeErr; delta != 0 {
		t.Fatalf("client cancel must not increment upstream_error_total, got delta=%d", delta)
	}

	// 5. Concurrent chaos burst mixing all 4 modes.
	var burstWG sync.WaitGroup
	const burstPerMode = 4
	for i := 0; i < burstPerMode; i++ {
		burstWG.Add(4)
		go func() {
			defer burstWG.Done()
			if r, err := sendJSON(context.Background(), "429", false); err == nil {
				_, _ = io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
			}
		}()
		go func() {
			defer burstWG.Done()
			if r, err := sendJSON(context.Background(), "502", false); err == nil {
				_, _ = io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
			}
		}()
		go func() {
			defer burstWG.Done()
			if r, err := sendJSON(context.Background(), "mid-stream-reset", true); err == nil {
				_, _ = io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
			}
		}()
		go func() {
			defer burstWG.Done()
			cctx, ccancel := context.WithCancel(context.Background())
			defer ccancel()
			r, err := sendJSON(cctx, "hang-until-cancel", true)
			if err != nil {
				return
			}
			buf := make([]byte, 128)
			_, _ = r.Body.Read(buf)
			ccancel()
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
		}()
	}
	burstWG.Wait()

	// Settle connections & verify zero leaked goroutines.
	drainAsyncLogRedaction(2 * time.Second)
	sharedProxyOutboundTransport.CloseIdleConnections()
	proxySrv.CloseClientConnections()
	upstreamSrv.CloseClientConnections()

	settleDeadline := time.Now().Add(3 * time.Second)
	var finalGoroutines int
	for {
		runtime.Gosched()
		runtime.GC()
		finalGoroutines = runtime.NumGoroutine()
		if finalGoroutines <= baselineGoroutines+1 || time.Now().After(settleDeadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalGoroutines > baselineGoroutines+1 {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		t.Fatalf("goroutine leak detected: baseline=%d final=%d\n%s", baselineGoroutines, finalGoroutines, string(buf[:n]))
	}
}

// Scenario 3: Fallback-profile failover + Circuit Breaker CLOSED -> OPEN -> HALF-OPEN -> CLOSED
// lifecycle while LocalFastPath=true.
func TestProxyE2EStressFallbackFailoverAndCircuitBreakerLifecycle(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	compilerCB = newCircuitBreaker(2, 120*time.Millisecond)
	fallbackCompilerCB = newCircuitBreaker(2, 120*time.Millisecond)

	proxyPolicyMu.Lock()
	proxyLocalFastPath = true
	proxyAsyncWarmup = false
	proxyMinRunes = 35
	proxyPolicyMu.Unlock()

	var (
		primaryFail  atomic.Bool
		backupFail   atomic.Bool
		primaryCalls atomic.Int32
		backupCalls  atomic.Int32
	)
	primaryFail.Store(true)

	primaryCompilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls.Add(1)
		if primaryFail.Load() {
			http.Error(w, "primary unavailable", http.StatusServiceUnavailable)
			return
		}
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		orig := decodeCompilerInput(t, body.Messages[1].Content).Original
		tag := extractStressReqTag(orig)
		writeModelContent(w, fmt.Sprintf("Primary compact %s.", tag))
	}))
	defer primaryCompilerSrv.Close()

	backupCompilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls.Add(1)
		if backupFail.Load() {
			http.Error(w, "backup unavailable", http.StatusServiceUnavailable)
			return
		}
		var body compilerRequestBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		orig := decodeCompilerInput(t, body.Messages[1].Content).Original
		tag := extractStressReqTag(orig)
		writeModelContent(w, fmt.Sprintf("Backup compact %s.", tag))
	}))
	defer backupCompilerSrv.Close()

	var lastUpstreamPrompt atomic.Value
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var doc map[string]any
		if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
			http.Error(w, "bad upstream json", http.StatusBadRequest)
			return
		}
		if msgs, ok := doc["messages"].([]any); ok && len(msgs) > 0 {
			if m0, ok := msgs[0].(map[string]any); ok {
				if content, ok := m0["content"].(string); ok {
					lastUpstreamPrompt.Store(content)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"cb-ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":20}}`)
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "primary",
		Profiles: map[string]Profile{
			"primary": {
				Name:            "primary",
				APIKey:          "pk",
				BaseURL:         primaryCompilerSrv.URL,
				Model:           "primary-m",
				UpstreamOpenAI:  upstreamSrv.URL + "/v1",
				FallbackProfile: "backup",
				TokenEncoding:   "estimate",
			},
			"backup": {
				Name:          "backup",
				APIKey:        "bk",
				BaseURL:       backupCompilerSrv.URL,
				Model:         "backup-m",
				TokenEncoding: "estimate",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	proxySrv := httptest.NewServer(newServerMux())
	defer proxySrv.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()

	sendPrompt := func(prompt string) *http.Response {
		raw, _ := json.Marshal(map[string]any{
			"model":    "gpt-4o",
			"messages": []any{map[string]any{"role": "user", "content": prompt}},
		})
		req, err := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/chat/completions", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-key")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("proxy request failed: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp
	}

	// Phase 1: CLOSED -> failover to backup -> primary CB trips to OPEN after 2 failures.
	if st := compilerCB.Status(); st["state"] != "CLOSED" {
		t.Fatalf("expected initial compilerCB CLOSED, got %+v", st)
	}
	beforeFailovers := proxyMetrics.compilerFailoverTotal.Load()

	r1 := sendPrompt(makeStressRedundantProse("REQTAG_CB1"))
	if r1.StatusCode != http.StatusOK || r1.Header.Get("X-Babel-Status") != "adopted" {
		t.Fatalf("request 1 failover failed: code=%d status=%q", r1.StatusCode, r1.Header.Get("X-Babel-Status"))
	}
	if got, _ := lastUpstreamPrompt.Load().(string); !strings.Contains(got, "Backup compact REQTAG_CB1") {
		t.Fatalf("expected backup compiler output on req 1, got %q", got)
	}

	r2 := sendPrompt(makeStressRedundantProse("REQTAG_CB2"))
	if r2.StatusCode != http.StatusOK || r2.Header.Get("X-Babel-Status") != "adopted" {
		t.Fatalf("request 2 failover failed: code=%d status=%q", r2.StatusCode, r2.Header.Get("X-Babel-Status"))
	}
	if st := compilerCB.Status(); st["state"] != "OPEN" {
		t.Fatalf("expected primary compilerCB OPEN after 2 failures, got %+v", st)
	}
	if proxyMetrics.compilerFailoverTotal.Load() < beforeFailovers+2 {
		t.Fatalf("expected at least 2 failovers recorded, got delta=%d", proxyMetrics.compilerFailoverTotal.Load()-beforeFailovers)
	}

	// Phase 2: Trip backup CB to OPEN as well, then confirm LocalFastPath <1ms deterministic
	// savings remain active while both CBs are OPEN with ZERO compiler calls.
	backupFail.Store(true)
	_ = sendPrompt(makeStressRedundantProse("REQTAG_CB3"))
	_ = sendPrompt(makeStressRedundantProse("REQTAG_CB4"))
	if st := fallbackCompilerCB.Status(); st["state"] != "OPEN" {
		t.Fatalf("expected fallbackCompilerCB OPEN after 2 failures, got %+v", st)
	}
	if st := compilerCB.Status(); st["state"] != "OPEN" {
		t.Fatalf("expected primary compilerCB still OPEN, got %+v", st)
	}

	primaryCalls.Store(0)
	backupCalls.Store(0)
	fillerPrompt := strings.Repeat("Please   note   that   in   order   to   verify   REQTAG_LOCALFAST   correctly,   we   should   always   preserve   every   exact   flag   carefully.   ", 2)
	localStart := time.Now()
	rLocal := sendPrompt(fillerPrompt)
	localElapsed := time.Since(localStart)
	if rLocal.StatusCode != http.StatusOK || rLocal.Header.Get("X-Babel-Status") != "adopted" {
		t.Fatalf("expected local_fast adopted while CB OPEN, got code=%d status=%q", rLocal.StatusCode, rLocal.Header.Get("X-Babel-Status"))
	}
	if localElapsed > 250*time.Millisecond {
		t.Fatalf("expected fast deterministic local_fast during CB OPEN, took %v", localElapsed)
	}
	if rLocal.Header.Get("X-Babel-Saved-Tokens") == "" {
		t.Fatalf("expected X-Babel-Saved-Tokens non-empty during CB OPEN local_fast")
	}
	if primaryCalls.Load() != 0 || backupCalls.Load() != 0 {
		t.Fatalf("expected 0 compiler LLM calls during CB OPEN, got primary=%d backup=%d", primaryCalls.Load(), backupCalls.Load())
	}
	if got, _ := lastUpstreamPrompt.Load().(string); len(got) >= len(fillerPrompt) {
		t.Fatalf("expected compacted text sent upstream during CB OPEN, got len=%d >= orig=%d", len(got), len(fillerPrompt))
	}

	// Phase 3: Wait past cooldown -> HALF-OPEN -> healthy primary probe returns CB to CLOSED.
	time.Sleep(150 * time.Millisecond)
	if st := compilerCB.Status(); st["state"] != "HALF-OPEN" {
		t.Fatalf("expected primary compilerCB HALF-OPEN after cooldown, got %+v", st)
	}

	primaryFail.Store(false)
	primaryCalls.Store(0)
	rProbe := sendPrompt(makeStressRedundantProse("REQTAG_PROBE"))
	if rProbe.StatusCode != http.StatusOK || rProbe.Header.Get("X-Babel-Status") != "adopted" {
		t.Fatalf("half-open probe failed: code=%d status=%q", rProbe.StatusCode, rProbe.Header.Get("X-Babel-Status"))
	}
	if primaryCalls.Load() < 2 {
		t.Fatalf("expected primary compiler to handle compile+audit probe, got %d calls", primaryCalls.Load())
	}
	if got, _ := lastUpstreamPrompt.Load().(string); !strings.Contains(got, "Primary compact REQTAG_PROBE") {
		t.Fatalf("expected primary compiled output after recovery, got %q", got)
	}
	if st := compilerCB.Status(); st["state"] != "CLOSED" || st["failures"].(int) != 0 {
		t.Fatalf("expected primary compilerCB CLOSED with 0 failures after probe success, got %+v", st)
	}

	sharedProxyOutboundTransport.CloseIdleConnections()
}

// Scenario 4: Persistence resilience for ~/.babel_audit_history.json,
// ~/.babel_savings.json, and ~/.babel_cache.json against corrupt/truncated disk
// files and concurrent read/write/clear operations under -race.
func TestProxyE2EStressPersistenceCorruptRecoveryConcurrent(t *testing.T) {
	t.Run("AuditHistory", func(t *testing.T) {
		isolateDomainIntegration(t)
		homeDir := isolateAuditHistoryState(t)

		histPath := auditHistoryFilePath()
		if !strings.HasPrefix(histPath, homeDir) {
			t.Fatalf("expected audit history inside isolated homeDir %s, got %s", homeDir, histPath)
		}

		corruptPayloads := [][]byte{
			[]byte(`{"schema_version":"audit-history-v1","entries":[{"id":"trunc"`),
			[]byte("\x00\xff\xfeCORRUPT_BINARY"),
			[]byte(`{"schema_version":"wrong-v0","entries":[]}`),
			[]byte(`{"schema_version":"audit-history-v1","blobs":{},"entries":[{"id":"dangling-1","orig_hash":"missing-hash","comp_hash":"missing-hash"}]}`),
		}
		for i, payload := range corruptPayloads {
			if err := os.WriteFile(histPath, payload, 0600); err != nil {
				t.Fatalf("write corrupt audit payload %d: %v", i, err)
			}
			loadAuditHistory()
		}

		startAuditHistoryFlusher()
		defer stopAuditHistoryFlusher()

		mux := newServerMux()
		var wg sync.WaitGroup
		const workers = 12
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					recordProxyAuditHistory(ProxyLog{
						ID:       fmt.Sprintf("hist-stress-%d-%d", id, i),
						Protocol: "openai",
						Role:     "user",
						Decision: "adopted",
						Strategy: "local_fast",
						Ratio:    "100→50 tok",
						Original: fmt.Sprintf("original text %d-%d", id, i),
						Compiled: fmt.Sprintf("compiled %d-%d", id, i),
					})
					switch i % 4 {
					case 0:
						saveAuditHistory()
					case 1:
						loadAuditHistory()
					case 2:
						rec := httptest.NewRecorder()
						mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/history?limit=10", nil))
					case 3:
						if id == 0 && i == 19 {
							rec := httptest.NewRecorder()
							mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/history", nil))
						}
					}
				}
			}(w)
		}
		wg.Wait()

		// Verify clean persistence & recovery after concurrent chaos.
		clearAuditHistory()
		recordProxyAuditHistory(ProxyLog{
			ID:       "hist-sentinel",
			Protocol: "anthropic",
			Role:     "system",
			Decision: "adopted",
			Strategy: "deep",
			Ratio:    "200→80 tok",
			Original: "sentinel original content",
			Compiled: "sentinel compiled",
		})
		saveAuditHistory()

		auditHistory.mu.Lock()
		auditHistory.resetLocked()
		auditHistory.mu.Unlock()
		loadAuditHistory()

		got, ok := findAuditHistoryByID("hist-sentinel")
		if !ok || got.Compiled != "sentinel compiled" {
			t.Fatalf("failed to recover clean audit history entry after reload: ok=%v entry=%+v", ok, got)
		}
		raw, err := os.ReadFile(histPath)
		if err != nil || !json.Valid(raw) {
			t.Fatalf("persisted audit history is invalid JSON: err=%v", err)
		}
	})

	t.Run("SavingsHistory", func(t *testing.T) {
		isolateDomainIntegration(t)
		isolateProxyState(t)
		savingsHistory.reset()
		t.Cleanup(func() { savingsHistory.reset() })

		savPath := savingsFilePath()
		homeDir := os.Getenv("HOME")
		if !strings.HasPrefix(savPath, homeDir) {
			t.Fatalf("expected savings history inside isolated homeDir %s, got %s", homeDir, savPath)
		}

		corruptPayloads := [][]byte{
			[]byte(`{"schema_version":"savings-v1","buckets":{"12345":`),
			[]byte("\x00\xffCORRUPT_SAVINGS"),
			[]byte(`{"schema_version":"old-v0","buckets":{}}`),
			[]byte(`{"schema_version":"savings-v1","buckets":{"not-an-int":{"proxy_orig":10}}}`),
		}
		for i, payload := range corruptPayloads {
			if err := os.WriteFile(savPath, payload, 0600); err != nil {
				t.Fatalf("write corrupt savings payload %d: %v", i, err)
			}
			loadSavingsHistory()
		}

		startSavingsFlusher()
		defer stopSavingsFlusher()

		mux := newServerMux()
		now := time.Now()
		var wg sync.WaitGroup
		const workers = 12
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					recordSavingsEvent("proxy", 100, 40, now.Add(-time.Duration(i%5)*time.Minute))
					switch i % 3 {
					case 0:
						saveSavingsHistory()
					case 1:
						loadSavingsHistory()
					case 2:
						rec := httptest.NewRecorder()
						mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/savings?range=1h", nil))
					}
				}
			}(w)
		}
		wg.Wait()

		savingsHistory.reset()
		recordSavingsEvent("proxy", 500, 200, now)
		if err := saveSavingsHistoryErr(); err != nil {
			t.Fatalf("saveSavingsHistoryErr failed: %v", err)
		}
		savingsHistory.reset()
		loadSavingsHistory()

		series, err := savingsHistory.query("1h", now)
		if err != nil {
			t.Fatalf("query savings after reload failed: %v", err)
		}
		if series.Totals.SavedTokens != 200 || series.Totals.OrigTokens != 500 {
			t.Fatalf("unexpected savings totals after recovery: %+v", series.Totals)
		}
		raw, err := os.ReadFile(savPath)
		if err != nil || !json.Valid(raw) {
			t.Fatalf("persisted savings history is invalid JSON: err=%v", err)
		}
	})

	t.Run("DiskCache", func(t *testing.T) {
		isolateDomainIntegration(t)
		isolateProxyState(t)

		cPath := cacheFilePath()
		homeDir := os.Getenv("HOME")
		if !strings.HasPrefix(cPath, filepath.Clean(homeDir)) {
			t.Fatalf("expected disk cache inside isolated homeDir %s, got %s", homeDir, cPath)
		}

		corruptPayloads := [][]byte{
			[]byte(`{"k1":{"compiled":"truncated`),
			[]byte("\x00\xffCORRUPT_CACHE"),
			[]byte(`null`),
		}
		for i, payload := range corruptPayloads {
			if err := os.WriteFile(cPath, payload, 0600); err != nil {
				t.Fatalf("write corrupt cache payload %d: %v", i, err)
			}
			initDiskCache()
		}

		stopFlush := startAsyncCacheFlusher(15 * time.Millisecond)
		defer stopFlush()

		var wg sync.WaitGroup
		const workers = 12
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					key := fmt.Sprintf("stress-cache-%d-%d", id, i)
					cacheMutex.Lock()
					setDiskCacheEntryLocked(key, CacheEntry{
						Compiled:   fmt.Sprintf("comp-%d-%d", id, i),
						LastAccess: time.Now().Unix(),
					})
					cacheMutex.Unlock()
					scheduleDiskCacheSave()

					switch i % 4 {
					case 0:
						saveDiskCacheOnly()
					case 1:
						initDiskCache()
					case 2:
						cacheMutex.RLock()
						_ = len(diskCache)
						cacheMutex.RUnlock()
					case 3:
						if id == 0 && i == 19 {
							clearAllRuntimeCaches()
						}
					}
				}
			}(w)
		}
		wg.Wait()

		clearAllRuntimeCaches()
		cacheMutex.Lock()
		setDiskCacheEntryLocked("sentinel-key", CacheEntry{
			Compiled:   "sentinel-compiled",
			LastAccess: time.Now().Unix(),
		})
		cacheMutex.Unlock()
		scheduleDiskCacheSave()
		stopFlush()

		cacheMutex.Lock()
		diskCache = make(map[string]CacheEntry)
		cacheMutex.Unlock()
		initDiskCache()

		cacheMutex.RLock()
		entry, ok := diskCache["sentinel-key"]
		cacheMutex.RUnlock()
		if !ok || entry.Compiled != "sentinel-compiled" {
			t.Fatalf("failed to recover clean disk cache entry: ok=%v entry=%+v", ok, entry)
		}
		raw, err := os.ReadFile(cPath)
		if err != nil || !json.Valid(raw) {
			t.Fatalf("persisted disk cache is invalid JSON: err=%v", err)
		}
	})
}

func makeWave16GitDiffFixture() string {
	var diff strings.Builder
	diff.WriteString("diff --git a/auth/middleware.go b/auth/middleware.go\n")
	diff.WriteString("index 8a31f21..c94e01b 100644\n")
	diff.WriteString("--- a/auth/middleware.go\n")
	diff.WriteString("+++ b/auth/middleware.go\n")
	for h := 0; h < 10; h++ {
		fmt.Fprintf(&diff, "@@ -%d,11 +%d,12 @@ func rule%d(ctx context.Context) error {\n", 20+h*20, 20+h*20, h)
		diff.WriteString(" \t// leading unchanged context line 1 with verbose audit commentary\n")
		diff.WriteString(" \t// leading unchanged context line 2 checking session state\n")
		diff.WriteString(" \t// leading unchanged context line 3 validating token claims\n")
		diff.WriteString("-\tif oldCheck() {\n")
		diff.WriteString("+\tif newCheck() {\n")
		diff.WriteString(" \t\treturn nil\n")
		diff.WriteString(" \t}\n")
		diff.WriteString(" \t// trailing unchanged context line 4 after branch\n")
		diff.WriteString(" \t// trailing unchanged context line 5 before return\n")
	}
	diff.WriteString("diff --git a/new_file.ts b/new_file.ts\n")
	diff.WriteString("new file mode 100644\n")
	diff.WriteString("index 0000000..1234abc\n")
	diff.WriteString("--- /dev/null\n")
	diff.WriteString("+++ b/new_file.ts\n")
	diff.WriteString("@@ -0,0 +1,2 @@\n")
	diff.WriteString("+export const addedFlag = true;\n")
	diff.WriteString("+export const maxRetries = 3;\n")
	diff.WriteString("diff --git a/old_name.go b/renamed_name.go\n")
	diff.WriteString("similarity index 98%\n")
	diff.WriteString("rename from old_name.go\n")
	diff.WriteString("rename to renamed_name.go\n")
	diff.WriteString("diff --git a/logo.png b/logo.png\n")
	diff.WriteString("index a1b2c3d..e4f5a6b 100644\n")
	diff.WriteString("Binary files a/logo.png and b/logo.png differ\n")
	return diff.String()
}

func makeWave16LsTreeFixture() string {
	var ls strings.Builder
	ls.WriteString("$ ls -la build/\ntotal 960\n")
	ls.WriteString("drwxr-xr-x  12 dev  staff     384 Dec 11 10:15 .\n")
	ls.WriteString("drwxr-xr-x  20 dev  staff     640 Dec 11 10:15 ..\n")
	ls.WriteString("lrwxr-xr-x   1 dev  staff      14 Dec 11 10:15 current -> release_v2\n")
	ls.WriteString("-rw-r--r--   1 dev  staff   12000 Dec 11 10:27 file  with  spaces 00.txt\n")
	for i := 0; i < 24; i++ {
		links := 1
		if i == 2 {
			links = 3
		}
		fmt.Fprintf(&ls, "-rw-r--r--   %d dev  staff   %5d Dec 11 10:15 artifact_%02d.js.map\n", links, 10000+i*128, i)
	}
	ls.WriteString("\nsrc/\n├── auth\n│   ├── middleware.ts\n│   └── session.ts\n└── generated\n")
	for i := 0; i < 14; i++ {
		prefix := "    ├── "
		if i == 13 {
			prefix = "    └── "
		}
		fmt.Fprintf(&ls, "%sgen_file_%02d.ts\n", prefix, i)
	}
	return ls.String()
}

func makeWave16ParallelTestsFixture() string {
	var sb strings.Builder
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&sb, "=== RUN   TestParallelCase_%02d\n=== PAUSE TestParallelCase_%02d\n", i, i)
	}
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&sb, "=== CONT  TestParallelCase_%02d\n--- PASS: TestParallelCase_%02d (0.01s)\n", i, i)
	}
	sb.WriteString("=== RUN   TestCriticalFailure\n    auth_test.go:88: expected 401, got 500\n--- FAIL: TestCriticalFailure (0.02s)\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&sb, "tests/test_auth.py::test_token_case_%02d PASSED                             [ %2d%%]\n", i, (i+1)*8)
	}
	sb.WriteString("tests/test_auth.py::test_expired_rejected FAILED                    [ 90%]\n")
	return sb.String()
}

func makeWave16LargeMarkdownTableFixture() string {
	var tbl strings.Builder
	tbl.WriteString("| Check ID | Module | Status | Latency |\n")
	tbl.WriteString("|-|:-:|:-|-:|\n")
	for i := 0; i < 42; i++ {
		status := "PASS"
		if i == 15 {
			status = "ERROR: timeout_exceeded"
		}
		fmt.Fprintf(&tbl, "| check_%02d | service_auth_module_component_v%d | %s | %dms |\n", i, i, status, 10+i)
	}
	return tbl.String()
}

// Scenario 5: Real HTTP + SSE end-to-end regression covering Waves 14-16 across
// all 4 protocols (/v1/messages, /v1/chat/completions, /v1/responses,
// /v1beta/models/...:generateContent & :streamGenerateContent):
// - Multi-turn Wave 16 coding-agent tool outputs (git diff preserving headers/@@
//   across turns, ls -l/tree preserving link count & multi-space filenames,
//   parallel go test + pytest preserving failures, >2KB Markdown table).
// - Nested cache_control + prompt_cache_key + cachedContent prefix-preservation
//   under real HTTP + SSE requests.
// - Mid-stream SSE error/abort zero-crediting (event: error, response.failed,
//   data:{"error":...}, and TCP abort) vs clean SSE completion crediting.
func TestProxyE2EWaves14To16MultiTurnProtocolsAndSSEErrors(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)

	proxyPolicyMu.Lock()
	proxySkipCacheControl = true
	proxyLocalFastPath = true
	proxyCompressToolResults = true
	proxyToolResultDistill = "epoch"
	proxyToolResultKeepRecent = 1
	proxyMinRunes = 35
	proxySkipNonProse = true
	proxyAsyncWarmup = false
	proxyPolicyMu.Unlock()

	const (
		nestedPrefix   = "Prefix user instruction preceding nested tool_result cache_control; must remain completely untouched."
		nestedTrailing = "In order to carefully verify the trailing operational rule, please note that you should always preserve every diagnostic line."
		nestedShort    = "Verify trailing rule & keep diagnostics."
	)

	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body compilerRequestBody
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad compiler req", http.StatusBadRequest)
			return
		}
		if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
			writeModelContent(w, `{"pass":true,"missing":[]}`)
			return
		}
		orig := ""
		if len(body.Messages) > 1 {
			orig = decodeCompilerInput(t, body.Messages[1].Content).Original
		}
		if orig == nestedPrefix {
			t.Errorf("compiler received cache_control-protected nested prefix: %q", orig)
		}
		if orig == nestedTrailing {
			writeModelContent(w, nestedShort)
			return
		}
		writeModelContent(w, "Preserve diagnostics & verify rules concisely.")
	}))
	defer compilerSrv.Close()

	var (
		capturedMu  sync.Mutex
		capturedRaw = make(map[string][]byte)
		sseMode     atomic.Value
	)
	sseMode.Store("ok")

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		if capID := r.Header.Get("X-Test-Capture-ID"); capID != "" {
			capturedMu.Lock()
			capturedRaw[capID] = raw
			capturedMu.Unlock()
		}

		mode, _ := sseMode.Load().(string)
		switch mode {
		case "anth_event_error":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_err\",\"usage\":{\"input_tokens\":45}}}\n\n")
			_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
			return
		case "resp_failed":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_err\"}}\n\n")
			_, _ = io.WriteString(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"failed\"}}}\n\n")
			return
		case "oa_json_error":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"rate limit\",\"type\":\"rate_limit_error\"}}\n\n")
			return
		case "gemini_json_error":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"error\":{\"code\":503,\"message\":\"upstream overloaded\"}}\n\n")
			return
		case "sse_abort":
			hj := w.(http.Hijacker)
			conn, rw, hErr := hj.Hijack()
			if hErr != nil {
				return
			}
			_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
			chunk := "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"
			_, _ = fmt.Fprintf(rw, "%x\r\n%s\r\n", len(chunk), chunk)
			_ = rw.Flush()
			_ = conn.Close()
			return
		}

		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		isStream, _ := doc["stream"].(bool)
		if isGeminiStreamGeneratePath(r.URL.Path) {
			isStream = true
		}

		switch {
		case r.URL.Path == "/v1/messages":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ok\",\"usage\":{\"input_tokens\":50}}}\n\n")
				_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"ok\"}}\n\n")
				_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"msg_ok","type":"message","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":50}}`)

		case r.URL.Path == "/v1/chat/completions":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"id\":\"chat_ok\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}],\"usage\":{\"prompt_tokens\":40}}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chat_ok","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":40}}`)

		case r.URL.Path == "/v1/responses":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n")
				_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"usage\":{\"input_tokens\":45}}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"resp_ok","output_text":"ok","usage":{"input_tokens":45}}`)

		case isGeminiGeneratePath(r.URL.Path):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]}}],\"usageMetadata\":{\"promptTokenCount\":55}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":55}}`)

		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "w18",
		Profiles: map[string]Profile{
			"w18": {
				Name:              "w18",
				APIKey:            "comp-key",
				BaseURL:           compilerSrv.URL,
				Model:             "w18-compiler",
				TokenEncoding:     "o200k_base",
				UpstreamOpenAI:    upstreamSrv.URL + "/v1",
				UpstreamAnthropic: upstreamSrv.URL,
				UpstreamGemini:    upstreamSrv.URL,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	proxySrv := httptest.NewServer(newServerMux())
	defer proxySrv.Close()

	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()

	doProxy := func(captureID, path string, headers map[string]string, payload map[string]any) (*http.Response, []byte) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, proxySrv.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if captureID != "" {
			req.Header.Set("X-Test-Capture-ID", captureID)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s request failed: %v", path, err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			t.Fatalf("%s body read failed: %v", path, readErr)
		}
		return resp, body
	}

	gitDiffOut := makeWave16GitDiffFixture()
	lsTreeOut := makeWave16LsTreeFixture()
	testRunnerOut := makeWave16ParallelTestsFixture()
	mdTableOut := makeWave16LargeMarkdownTableFixture()
	recentOut := "recent build ok: 12 targets up-to-date"

	if len(mdTableOut) <= 2048 {
		t.Fatalf("expected markdown table fixture >2KB, got %d bytes", len(mdTableOut))
	}

	assertWave16DistilledContent := func(t *testing.T, label, got string) {
		t.Helper()
		for _, mustKeep := range []string{
			"diff --git a/auth/middleware.go b/auth/middleware.go",
			"@@ -200,11 +200,12 @@ func rule9(ctx context.Context) error {",
			"-\tif oldCheck() {",
			"+\tif newCheck() {",
			"diff --git a/new_file.ts b/new_file.ts",
			"new file mode 100644",
			"rename from old_name.go",
			"rename to renamed_name.go",
			"Binary files a/logo.png and b/logo.png differ",
			"[ls -l common: -rw-r--r-- 1 dev:staff Dec 11 10:15]",
			"-rw-r--r-- 3 dev staff",
			"file  with  spaces 00.txt",
			"current -> release_v2",
			"├── auth",
			"TestCriticalFailure",
			"auth_test.go:88: expected 401, got 500",
			"--- FAIL: TestCriticalFailure",
			"tests/test_auth.py::test_expired_rejected FAILED",
			"| Check ID | Module | Status | Latency |",
			"|-|:-:|:-|-:|",
			"ERROR: timeout_exceeded",
			recentOut,
		} {
			if !strings.Contains(got, mustKeep) {
				t.Fatalf("%s missing required Wave 16 preserved output %q", label, mustKeep)
			}
		}
		for _, dropped := range []string{"index 8a31f21..c94e01b", "--- a/auth/middleware.go", "+++ b/auth/middleware.go"} {
			if strings.Contains(got, dropped) {
				t.Fatalf("%s failed to fold redundant diff header %q", label, dropped)
			}
		}
	}

	// --- Subtest 1: Multi-turn Wave 16 coding-agent tool outputs across ALL 4 protocols ---
	t.Run("MultiTurnWave16AcrossAll4Protocols", func(t *testing.T) {
		// 1a) OpenAI Chat (/v1/chat/completions): multi-turn evolution from Turn 2 (before epoch=4)
		// through Turn 5 (epoch=4 reached, SSE stream=true), verifying git diff preserves headers/@@ across turns.
		oaMsgs := []any{
			map[string]any{"role": "system", "content": "Analyze tool outputs accurately."},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "c1", "content": gitDiffOut},
		}
		respT1, _ := doProxy("oa_t1", "/v1/chat/completions", map[string]string{"Authorization": "Bearer oa-k"}, map[string]any{
			"model": "gpt-4o", "messages": append(append([]any{}, oaMsgs...), map[string]any{"role": "user", "content": "Check diff"}),
		})
		if respT1.StatusCode != http.StatusOK {
			t.Fatalf("oa turn 1 status=%d", respT1.StatusCode)
		}

		oaMsgs = append(oaMsgs,
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c2", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "c2", "content": lsTreeOut},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c3", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "c3", "content": testRunnerOut},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c4", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "c4", "content": mdTableOut},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c5", "type": "function"}}},
			map[string]any{"role": "tool", "tool_call_id": "c5", "content": recentOut},
			map[string]any{"role": "user", "content": "Summarize all checks"},
		)
		respT5, bodyT5 := doProxy("oa_t5", "/v1/chat/completions", map[string]string{"Authorization": "Bearer oa-k"}, map[string]any{
			"model": "gpt-4o", "stream": true, "messages": oaMsgs,
		})
		if respT5.StatusCode != http.StatusOK || respT5.Header.Get("X-Babel-Status") != "adopted" || !strings.Contains(string(bodyT5), "data: [DONE]") {
			t.Fatalf("oa turn 5 SSE failed: code=%d status=%q body=%q", respT5.StatusCode, respT5.Header.Get("X-Babel-Status"), string(bodyT5))
		}

		// 1b) Anthropic Messages (/v1/messages, SSE stream=true) with system[0] cache_control
		anthSys := "Stable Anthropic coding policy."
		respAnth, bodyAnth := doProxy("anth_t5", "/v1/messages", map[string]string{"x-api-key": "anth-k"}, map[string]any{
			"model":      "claude-sonnet-4",
			"max_tokens": 128,
			"stream":     true,
			"system":     []any{map[string]any{"type": "text", "text": anthSys, "cache_control": map[string]any{"type": "ephemeral"}}},
			"messages": []any{
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a1", "name": "bash", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a1", "content": gitDiffOut}}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a2", "name": "bash", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a2", "content": lsTreeOut}}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a3", "name": "bash", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a3", "content": testRunnerOut}}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a4", "name": "bash", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a4", "content": mdTableOut}}},
				map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a5", "name": "bash", "input": map[string]any{}}}},
				map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a5", "content": recentOut}}},
				map[string]any{"role": "user", "content": "Report status"},
			},
		})
		if respAnth.StatusCode != http.StatusOK || respAnth.Header.Get("X-Babel-Status") != "adopted" || !strings.Contains(string(bodyAnth), "message_stop") {
			t.Fatalf("anthropic turn 5 SSE failed: code=%d status=%q", respAnth.StatusCode, respAnth.Header.Get("X-Babel-Status"))
		}

		// 1c) OpenAI Responses (/v1/responses, SSE stream=true)
		respResp, bodyResp := doProxy("resp_t5", "/v1/responses", map[string]string{"Authorization": "Bearer oa-k"}, map[string]any{
			"model":        "gpt-5",
			"stream":       true,
			"instructions": "Review repo tool outputs.",
			"input": []any{
				map[string]any{"type": "function_call", "call_id": "r1", "name": "bash"},
				map[string]any{"type": "function_call_output", "call_id": "r1", "output": gitDiffOut},
				map[string]any{"type": "function_call", "call_id": "r2", "name": "bash"},
				map[string]any{"type": "function_call_output", "call_id": "r2", "output": lsTreeOut},
				map[string]any{"type": "function_call", "call_id": "r3", "name": "bash"},
				map[string]any{"type": "function_call_output", "call_id": "r3", "output": testRunnerOut},
				map[string]any{"type": "function_call", "call_id": "r4", "name": "bash"},
				map[string]any{"type": "function_call_output", "call_id": "r4", "output": mdTableOut},
				map[string]any{"type": "function_call", "call_id": "r5", "name": "bash"},
				map[string]any{"type": "function_call_output", "call_id": "r5", "output": recentOut},
				map[string]any{"role": "user", "content": "Summarize"},
			},
		})
		if respResp.StatusCode != http.StatusOK || respResp.Header.Get("X-Babel-Status") != "adopted" || !strings.Contains(string(bodyResp), "response.completed") {
			t.Fatalf("responses turn 5 SSE failed: code=%d status=%q", respResp.StatusCode, respResp.Header.Get("X-Babel-Status"))
		}

		// 1d) Gemini (/v1beta/models/gemini-2.5-flash:streamGenerateContent)
		respGem, bodyGem := doProxy("gem_t5", "/v1beta/models/gemini-2.5-flash:streamGenerateContent", map[string]string{"x-goog-api-key": "gem-k"}, map[string]any{
			"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": "Audit repository."}}},
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": gitDiffOut}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": lsTreeOut}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": testRunnerOut}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": mdTableOut}}}}},
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": recentOut}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Summarize"}}},
			},
		})
		if respGem.StatusCode != http.StatusOK || respGem.Header.Get("X-Babel-Status") != "adopted" || !strings.Contains(string(bodyGem), "usageMetadata") {
			t.Fatalf("gemini turn 5 SSE failed: code=%d status=%q", respGem.StatusCode, respGem.Header.Get("X-Babel-Status"))
		}

		capturedMu.Lock()
		defer capturedMu.Unlock()
		// Verify exact unescaped contents for each protocol's captured payload.
		var oaT1Doc, oaDoc, anthDoc, respDoc, gemDoc map[string]any
		for _, pair := range []struct {
			id  string
			dst *map[string]any
		}{
			{"oa_t1", &oaT1Doc},
			{"oa_t5", &oaDoc},
			{"anth_t5", &anthDoc},
			{"resp_t5", &respDoc},
			{"gem_t5", &gemDoc},
		} {
			if err := json.Unmarshal(capturedRaw[pair.id], pair.dst); err != nil {
				t.Fatalf("%s invalid upstream JSON: %v", pair.id, err)
			}
		}

		// Across turns: Turn 1 (before epoch=4) preserved full git diff headers/@@,
		// and Turn 5 (after epoch=4) distilled git diff while still preserving every file/@@ header.
		oaT1Diff, _ := oaT1Doc["messages"].([]any)[2].(map[string]any)["content"].(string)
		if !strings.Contains(oaT1Diff, "diff --git a/auth/middleware.go b/auth/middleware.go") ||
			!strings.Contains(oaT1Diff, "@@ -200,11 +200,12 @@ func rule9(ctx context.Context) error {") {
			t.Fatalf("oa turn 1 git diff unexpectedly altered: %q", oaT1Diff)
		}

		oaMsgsOut := oaDoc["messages"].([]any)
		oaJoined := fmt.Sprintf("%s\n%s\n%s\n%s\n%s",
			oaMsgsOut[2].(map[string]any)["content"],
			oaMsgsOut[4].(map[string]any)["content"],
			oaMsgsOut[6].(map[string]any)["content"],
			oaMsgsOut[8].(map[string]any)["content"],
			oaMsgsOut[10].(map[string]any)["content"],
		)
		assertWave16DistilledContent(t, "openai_chat", oaJoined)

		anthMsgsOut := anthDoc["messages"].([]any)
		if anthDoc["system"].([]any)[0].(map[string]any)["text"] != anthSys {
			t.Fatalf("anthropic system[0] cache_control prefix mutated")
		}
		anthJoined := fmt.Sprintf("%s\n%s\n%s\n%s\n%s",
			anthMsgsOut[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"],
			anthMsgsOut[3].(map[string]any)["content"].([]any)[0].(map[string]any)["content"],
			anthMsgsOut[5].(map[string]any)["content"].([]any)[0].(map[string]any)["content"],
			anthMsgsOut[7].(map[string]any)["content"].([]any)[0].(map[string]any)["content"],
			anthMsgsOut[9].(map[string]any)["content"].([]any)[0].(map[string]any)["content"],
		)
		assertWave16DistilledContent(t, "anthropic_messages", anthJoined)

		respInputOut := respDoc["input"].([]any)
		respJoined := fmt.Sprintf("%s\n%s\n%s\n%s\n%s",
			respInputOut[1].(map[string]any)["output"],
			respInputOut[3].(map[string]any)["output"],
			respInputOut[5].(map[string]any)["output"],
			respInputOut[7].(map[string]any)["output"],
			respInputOut[9].(map[string]any)["output"],
		)
		assertWave16DistilledContent(t, "openai_responses", respJoined)

		gemContentsOut := gemDoc["contents"].([]any)
		gemJoined := fmt.Sprintf("%s\n%s\n%s\n%s\n%s",
			gemContentsOut[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"],
			gemContentsOut[3].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"],
			gemContentsOut[5].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"],
			gemContentsOut[7].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"],
			gemContentsOut[9].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"],
		)
		assertWave16DistilledContent(t, "gemini", gemJoined)
	})

	// --- Subtest 2: Nested cache_control + prompt_cache_key + cachedContent under HTTP+SSE ---
	t.Run("NestedCacheControlAndPromptCacheKeyPrefixPreservationSSE", func(t *testing.T) {
		rawToolOut := "\u001b[32mExit code: 0\u001b[0m\n{\n  \"status\": \"ok\",\n  \"items\": [\n    {\"id\": \"x-1\", \"note\": \"historical output\"}\n  ]\n}\n"

		// 2a) Anthropic nested tool_result cache_control + SSE
		respA, _ := doProxy("nested_anth", "/v1/messages", map[string]string{"x-api-key": "anth-k"}, map[string]any{
			"model":      "claude-sonnet-4",
			"max_tokens": 64,
			"stream":     true,
			"messages": []any{
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "text", "text": nestedPrefix},
						map[string]any{
							"type":        "tool_result",
							"tool_use_id": "tu_nested",
							"content": []any{
								map[string]any{"type": "text", "text": rawToolOut, "cache_control": map[string]any{"type": "ephemeral"}},
							},
						},
						map[string]any{"type": "text", "text": nestedTrailing},
					},
				},
			},
		})
		if respA.StatusCode != http.StatusOK || respA.Header.Get("X-Babel-Status") != "adopted" {
			t.Fatalf("nested anthropic SSE status=%d babel=%q", respA.StatusCode, respA.Header.Get("X-Babel-Status"))
		}

		// 2b) OpenAI Chat prompt_cache_key protects tool schema + historical tool output + nested cache_control
		respOAKey, _ := doProxy("oa_key", "/v1/chat/completions", map[string]string{"Authorization": "Bearer oa-k"}, map[string]any{
			"model":            "gpt-4o",
			"stream":           true,
			"prompt_cache_key": "sess-w18-oa",
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name":       "inspect",
						"parameters": map[string]any{"type": "object", "required": []any{}, "properties": map[string]any{}},
					},
				},
			},
			"messages": []any{
				map[string]any{"role": "system", "content": nestedTrailing},
				map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "k1", "type": "function"}}},
				map[string]any{"role": "tool", "tool_call_id": "k1", "content": rawToolOut},
				map[string]any{"role": "user", "content": nestedTrailing},
			},
		})
		if respOAKey.StatusCode != http.StatusOK {
			t.Fatalf("openai prompt_cache_key SSE status=%d", respOAKey.StatusCode)
		}

		// 2c) OpenAI Chat nested cache_control inside content parts
		respOANested, _ := doProxy("nested_oa", "/v1/chat/completions", map[string]string{"Authorization": "Bearer oa-k"}, map[string]any{
			"model":  "gpt-4o",
			"stream": true,
			"messages": []any{
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "text", "text": nestedPrefix},
						map[string]any{
							"type": "tool_result",
							"content": []any{
								map[string]any{"type": "text", "text": "cached nested", "cache_control": map[string]any{"type": "ephemeral"}},
							},
						},
						map[string]any{"type": "text", "text": nestedTrailing},
					},
				},
			},
		})
		if respOANested.StatusCode != http.StatusOK || respOANested.Header.Get("X-Babel-Status") != "adopted" {
			t.Fatalf("nested openai SSE status=%d babel=%q", respOANested.StatusCode, respOANested.Header.Get("X-Babel-Status"))
		}

		// 2d) OpenAI Responses prompt_cache_key + nested cache_control
		respRKey, _ := doProxy("resp_key", "/v1/responses", map[string]string{"Authorization": "Bearer oa-k"}, map[string]any{
			"model":            "gpt-5",
			"stream":           true,
			"prompt_cache_key": "sess-w18-resp",
			"instructions":     nestedTrailing,
			"input": []any{
				map[string]any{"type": "function_call", "call_id": "rk1", "name": "inspect"},
				map[string]any{"type": "function_call_output", "call_id": "rk1", "output": rawToolOut},
				map[string]any{
					"type": "message",
					"role": "user",
					"content": []any{
						map[string]any{"type": "input_text", "text": nestedPrefix},
						map[string]any{
							"type": "tool_result",
							"content": []any{
								map[string]any{"type": "input_text", "text": "cached nested", "cache_control": map[string]any{"type": "ephemeral"}},
							},
						},
						map[string]any{"type": "input_text", "text": nestedTrailing},
					},
				},
			},
		})
		if respRKey.StatusCode != http.StatusOK {
			t.Fatalf("responses prompt_cache_key SSE status=%d", respRKey.StatusCode)
		}

		// 2e) Gemini cachedContent protects systemInstruction + tools + historical functionResponse
		respGemCache, _ := doProxy("gem_cache", "/v1beta/models/gemini-2.5-flash:streamGenerateContent", map[string]string{"x-goog-api-key": "gem-k"}, map[string]any{
			"cachedContent":     "cachedContents/w18-gem",
			"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": nestedTrailing}}},
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "inspect", "args": map[string]any{}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "inspect", "response": map[string]any{"output": rawToolOut}}}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": nestedTrailing}}},
			},
		})
		if respGemCache.StatusCode != http.StatusOK {
			t.Fatalf("gemini cachedContent SSE status=%d", respGemCache.StatusCode)
		}

		// 2f) Anthropic top-level cache_control (automatic caching with ttl) protects everything wholesale under SSE
		respAnthTop, _ := doProxy("anth_top_cc", "/v1/messages", map[string]string{"x-api-key": "anth-k"}, map[string]any{
			"model":         "claude-sonnet-4",
			"max_tokens":    64,
			"stream":        true,
			"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"},
			"system":        nestedTrailing,
			"messages":      []any{map[string]any{"role": "user", "content": nestedTrailing}},
		})
		if respAnthTop.StatusCode != http.StatusOK {
			t.Fatalf("anthropic top-level cache_control SSE status=%d", respAnthTop.StatusCode)
		}

		capturedMu.Lock()
		defer capturedMu.Unlock()

		var anthDoc, oaKeyDoc, oaNestedDoc, respKeyDoc, gemCacheDoc, anthTopDoc map[string]any
		_ = json.Unmarshal(capturedRaw["nested_anth"], &anthDoc)
		_ = json.Unmarshal(capturedRaw["oa_key"], &oaKeyDoc)
		_ = json.Unmarshal(capturedRaw["nested_oa"], &oaNestedDoc)
		_ = json.Unmarshal(capturedRaw["resp_key"], &respKeyDoc)
		_ = json.Unmarshal(capturedRaw["gem_cache"], &gemCacheDoc)
		_ = json.Unmarshal(capturedRaw["anth_top_cc"], &anthTopDoc)

		anthParts := anthDoc["messages"].([]any)[0].(map[string]any)["content"].([]any)
		if anthParts[0].(map[string]any)["text"] != nestedPrefix || anthParts[2].(map[string]any)["text"] != nestedShort {
			t.Fatalf("anthropic nested cache_control failed: %+v", anthParts)
		}
		if oaKeyDoc["messages"].([]any)[0].(map[string]any)["content"] != nestedTrailing ||
			oaKeyDoc["messages"].([]any)[2].(map[string]any)["content"] != rawToolOut ||
			!strings.Contains(string(capturedRaw["oa_key"]), `"required":[]`) {
			t.Fatalf("openai prompt_cache_key mutated protected prefix/tool: %s", string(capturedRaw["oa_key"]))
		}
		oaNestedParts := oaNestedDoc["messages"].([]any)[0].(map[string]any)["content"].([]any)
		if oaNestedParts[0].(map[string]any)["text"] != nestedPrefix || oaNestedParts[2].(map[string]any)["text"] != nestedShort {
			t.Fatalf("openai nested cache_control failed: %+v", oaNestedParts)
		}
		if respKeyDoc["instructions"] != nestedTrailing ||
			respKeyDoc["input"].([]any)[1].(map[string]any)["output"] != rawToolOut {
			t.Fatalf("responses prompt_cache_key mutated protected prefix/tool")
		}
		respParts := respKeyDoc["input"].([]any)[2].(map[string]any)["content"].([]any)
		if respParts[0].(map[string]any)["text"] != nestedPrefix || respParts[2].(map[string]any)["text"] != nestedShort {
			t.Fatalf("responses nested cache_control failed: %+v", respParts)
		}
		if gemCacheDoc["systemInstruction"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"] != nestedTrailing ||
			gemCacheDoc["contents"].([]any)[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"] != rawToolOut {
			t.Fatalf("gemini cachedContent mutated protected prefix/tool")
		}
		if anthTopDoc["system"] != nestedTrailing || anthTopDoc["messages"].([]any)[0].(map[string]any)["content"] != nestedTrailing {
			t.Fatalf("anthropic top-level cache_control mutated protected payload: %+v", anthTopDoc)
		}
	})

	// --- Subtest 3: Mid-stream SSE errors/aborts yield zero savings crediting across ALL 4 protocols ---
	t.Run("MidStreamSSEErrorsAndAbortsZeroCreditingAll4Protocols", func(t *testing.T) {
		prettyJSON := "{\n  \"service\": \"w18-worker\",\n  \"timeout_ms\": 1500,\n  \"retries\": 3,\n  \"strict\": true,\n  \"rules\": [\n    \"never_credit_failed_sse\"\n  ]\n}"

		type sseErrCase struct {
			name          string
			mode          string
			path          string
			authHdr       string
			authVal       string
			payload       map[string]any
			expectReadErr bool
		}
		cases := []sseErrCase{
			{
				name:    "anthropic_event_error",
				mode:    "anth_event_error",
				path:    "/v1/messages",
				authHdr: "x-api-key",
				authVal: "anth-k",
				payload: map[string]any{
					"model": "claude-sonnet-4", "max_tokens": 64, "stream": true,
					"messages": []any{map[string]any{"role": "user", "content": prettyJSON}},
				},
			},
			{
				name:    "responses_response_failed",
				mode:    "resp_failed",
				path:    "/v1/responses",
				authHdr: "Authorization",
				authVal: "Bearer oa-k",
				payload: map[string]any{
					"model": "gpt-5", "stream": true, "input": prettyJSON,
				},
			},
			{
				name:    "openai_sse_json_error",
				mode:    "oa_json_error",
				path:    "/v1/chat/completions",
				authHdr: "Authorization",
				authVal: "Bearer oa-k",
				payload: map[string]any{
					"model": "gpt-4o", "stream": true,
					"messages": []any{map[string]any{"role": "user", "content": prettyJSON}},
				},
			},
			{
				name:    "gemini_sse_json_error",
				mode:    "gemini_json_error",
				path:    "/v1beta/models/gemini-2.5-flash:streamGenerateContent",
				authHdr: "x-goog-api-key",
				authVal: "gem-k",
				payload: map[string]any{
					"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": prettyJSON}}}},
				},
			},
			{
				name:    "openai_mid_stream_tcp_abort",
				mode:    "sse_abort",
				path:    "/v1/chat/completions",
				authHdr: "Authorization",
				authVal: "Bearer oa-k",
				payload: map[string]any{
					"model": "gpt-4o", "stream": true,
					"messages": []any{map[string]any{"role": "user", "content": prettyJSON}},
				},
				expectReadErr: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sseMode.Store(tc.mode)
				defer sseMode.Store("ok")

				beforeMetrics := proxyMetricsSnapshot()
				beforeBreakdown := proxyBreakdownSnapshot()
				beforeSeries, _ := savingsHistory.query("1h", time.Now())

				raw, _ := json.Marshal(tc.payload)
				req, err := http.NewRequest(http.MethodPost, proxySrv.URL+tc.path, bytes.NewReader(raw))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set(tc.authHdr, tc.authVal)
				resp, err := client.Do(req)
				if err != nil {
					t.Fatalf("do request: %v", err)
				}
				_, readErr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if tc.expectReadErr && readErr == nil {
					t.Fatalf("expected mid-stream read error, got nil")
				}
				if !tc.expectReadErr && readErr != nil {
					t.Fatalf("unexpected read error: %v", readErr)
				}

				drainAsyncLogRedaction(time.Second)
				afterMetrics := proxyMetricsSnapshot()
				if afterMetrics["adopted_total"] != beforeMetrics["adopted_total"] ||
					afterMetrics["adopted_saved_tokens_total"] != beforeMetrics["adopted_saved_tokens_total"] ||
					afterMetrics["adopted_orig_tokens_total"] != beforeMetrics["adopted_orig_tokens_total"] {
					t.Fatalf("credited adopted savings on failed SSE (%s): before=%v after=%v", tc.name, beforeMetrics, afterMetrics)
				}
				if afterMetrics["upstream_error_total"]-beforeMetrics["upstream_error_total"] != 1 {
					t.Fatalf("expected upstream_error_total +1, got %d", afterMetrics["upstream_error_total"]-beforeMetrics["upstream_error_total"])
				}
				afterBreakdown := proxyBreakdownSnapshot()
				beforeRoles := beforeBreakdown["by_role"].(map[string]map[string]uint64)
				afterRoles := afterBreakdown["by_role"].(map[string]map[string]uint64)
				for role, vals := range afterRoles {
					if vals["saved_tokens"] != beforeRoles[role]["saved_tokens"] {
						t.Fatalf("credited role %s saved_tokens on failed SSE: %d -> %d", role, beforeRoles[role]["saved_tokens"], vals["saved_tokens"])
					}
				}
				beforeProto := beforeBreakdown["by_protocol"].(map[string]map[string]uint64)
				afterProto := afterBreakdown["by_protocol"].(map[string]map[string]uint64)
				for proto, vals := range afterProto {
					if vals["saved_tokens"] != beforeProto[proto]["saved_tokens"] {
						t.Fatalf("credited protocol %s saved_tokens on failed SSE: %d -> %d", proto, beforeProto[proto]["saved_tokens"], vals["saved_tokens"])
					}
				}
				afterSeries, _ := savingsHistory.query("1h", time.Now())
				if afterSeries.Totals.ProxySaved != beforeSeries.Totals.ProxySaved {
					t.Fatalf("recorded savingsHistory on failed SSE: %d -> %d", beforeSeries.Totals.ProxySaved, afterSeries.Totals.ProxySaved)
				}
				logsMutex.RLock()
				latest := proxyLogs[0]
				logsMutex.RUnlock()
				if latest.Decision != "upstream_error" {
					t.Fatalf("expected latest log Decision=upstream_error, got %q", latest.Decision)
				}
			})
		}

		// Negative control: clean Responses SSE DOES credit adopted_total +1 and saved_tokens > 0.
		sseMode.Store("ok")
		before := proxyMetricsSnapshot()
		rawOK, _ := json.Marshal(map[string]any{"model": "gpt-5", "stream": true, "input": prettyJSON})
		reqOK, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/responses", bytes.NewReader(rawOK))
		reqOK.Header.Set("Content-Type", "application/json")
		reqOK.Header.Set("Authorization", "Bearer oa-k")
		respOK, err := client.Do(reqOK)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(respOK.Body)
		_ = respOK.Body.Close()
		drainAsyncLogRedaction(time.Second)
		after := proxyMetricsSnapshot()
		if after["adopted_total"]-before["adopted_total"] != 1 || after["adopted_saved_tokens_total"] <= before["adopted_saved_tokens_total"] {
			t.Fatalf("expected clean Responses SSE to credit adopted_total +1 and saved tokens: before=%v after=%v", before, after)
		}
	})

	drainAsyncLogRedaction(2 * time.Second)
	sharedProxyOutboundTransport.CloseIdleConnections()
}

// Scenario 6 (Wave 22-24): Concurrent SSE proxy + shadow warmup + /api/compile alongside
// live POST /api/config hot-reload (profile/target switches for CircuitBreaker.SyncTarget),
// followed by graceful shutdown() and fresh store reload from temp HOME.
func TestProxyChaosConfigHotReloadGracefulShutdownPersistence(t *testing.T) {
	isolateDomainIntegration(t)
	homeDir := isolateAuditHistoryState(t)
	resetProxySpeedVars(t)
	savingsHistory.reset()
	t.Cleanup(func() {
		savingsHistory.reset()
		resetToolResultMemoCache()
	})

	oldShutdownTimeout := serverShutdownTimeout
	serverShutdownTimeout = 5 * time.Second
	t.Cleanup(func() { serverShutdownTimeout = oldShutdownTimeout })

	var (
		compilerAHits atomic.Int64
		compilerBHits atomic.Int64
		upstreamHits  atomic.Int64
	)

	makeMockCompiler := func(name string, hits *atomic.Int64) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			var body compilerRequestBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad compiler json", http.StatusBadRequest)
				return
			}
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				writeModelContent(w, `{"pass":true,"missing":[]}`)
				return
			}
			orig := ""
			if len(body.Messages) > 1 {
				orig = decodeCompilerInput(t, body.Messages[1].Content).Original
			}
			tag := extractStressReqTag(orig)
			if tag == "" {
				tag = "CHAOS_" + name
			}
			writeModelContent(w, fmt.Sprintf("Policy %s: preserve `retry=3`, `TLS1.3`.", tag))
		}))
	}

	compilerA := makeMockCompiler("A", &compilerAHits)
	defer compilerA.Close()
	compilerB := makeMockCompiler("B", &compilerBHits)
	defer compilerB.Close()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read err", http.StatusBadRequest)
			return
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			http.Error(w, "bad upstream json", http.StatusBadRequest)
			return
		}
		tag := extractStressReqTag(string(raw))
		if tag == "" {
			tag = "CHAOS_SSE"
		}
		isStream, _ := doc["stream"].(bool)
		switch r.URL.Path {
		case "/v1/chat/completions":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "data: {\"id\":\"chat-%s\",\"choices\":[{\"delta\":{\"content\":\"ok %s \"}}]}\n\n", tag, tag)
				if fl != nil {
					fl.Flush()
				}
				time.Sleep(15 * time.Millisecond)
				_, _ = fmt.Fprintf(w, "data: {\"id\":\"chat-%s\",\"choices\":[{\"delta\":{\"content\":\"done\"}}],\"usage\":{\"prompt_tokens\":64}}\n\n", tag)
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"chat-%s","choices":[{"message":{"role":"assistant","content":"ok %s"}}],"usage":{"prompt_tokens":64}}`, tag, tag)
		case "/v1/messages":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-%s\",\"usage\":{\"input_tokens\":72}}}\n\n", tag)
				if fl != nil {
					fl.Flush()
				}
				time.Sleep(15 * time.Millisecond)
				_, _ = fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"ok %s\"}}\n\n", tag)
				_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"msg-%s","type":"message","content":[{"type":"text","text":"ok %s"}],"usage":{"input_tokens":72}}`, tag, tag)
		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	initialCfg := Config{
		ActiveProfile: "profile-a",
		Profiles: map[string]Profile{
			"profile-a": {
				Name:              "profile-a",
				APIKey:            "comp-key-a",
				BaseURL:           compilerA.URL,
				Model:             "chaos-model-a",
				FallbackProfile:   "fb-a",
				TokenEncoding:     "o200k_base",
				UpstreamOpenAI:    upstreamSrv.URL + "/v1",
				UpstreamAnthropic: upstreamSrv.URL,
			},
			"profile-b": {
				Name:              "profile-b",
				APIKey:            "comp-key-b",
				BaseURL:           compilerB.URL,
				Model:             "chaos-model-b",
				FallbackProfile:   "fb-b",
				TokenEncoding:     "o200k_base",
				UpstreamOpenAI:    upstreamSrv.URL + "/v1",
				UpstreamAnthropic: upstreamSrv.URL,
			},
			"fb-a": {
				Name:    "fb-a",
				APIKey:  "fb-key-a",
				BaseURL: compilerB.URL,
				Model:   "fb-model-a",
			},
			"fb-b": {
				Name:    "fb-b",
				APIKey:  "fb-key-b",
				BaseURL: compilerA.URL,
				Model:   "fb-model-b",
			},
		},
	}
	if err := writeConfigFile(initialCfg); err != nil {
		t.Fatal(err)
	}

	runtime.GC()
	baselineGoroutines := runtime.NumGoroutine()

	compilerCB = newCircuitBreaker(2, 30*time.Second)
	fallbackCompilerCB = newCircuitBreaker(2, 30*time.Second)

	addr, shutdown, errCh, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	t.Cleanup(shutdown)

	baseURL := "http://" + addr
	httpClient := &http.Client{Timeout: 10 * time.Second}
	defer httpClient.CloseIdleConnections()

	// Verify CircuitBreaker.SyncTarget resets OPEN breakers across POST /api/config profile switch.
	compilerCB.SyncTarget(compilerCBTargetKey(initialCfg.Profiles["profile-a"]))
	compilerCB.RecordFailureWithReason("chaos trip profile-a")
	compilerCB.RecordFailureWithReason("chaos trip profile-a")
	fallbackCompilerCB.SyncTarget(compilerCBTargetKey(initialCfg.Profiles["fb-a"]))
	fallbackCompilerCB.RecordFailureWithReason("chaos trip fb-a")
	fallbackCompilerCB.RecordFailureWithReason("chaos trip fb-a")
	if compilerCB.Status()["state"] != "OPEN" || fallbackCompilerCB.Status()["state"] != "OPEN" {
		t.Fatalf("expected breakers OPEN before hot-reload: primary=%+v fallback=%+v", compilerCB.Status(), fallbackCompilerCB.Status())
	}

	postJSON := func(path string, headers map[string]string, payload any) (int, []byte, error) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		req, err := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewReader(raw))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, body, readErr
	}

	if code, body, err := postJSON("/api/config", nil, map[string]any{
		"action":       "switch",
		"profile_name": "profile-b",
	}); err != nil || code != http.StatusOK {
		t.Fatalf("initial hot-reload switch failed: code=%d err=%v body=%s", code, err, string(body))
	}
	if st := compilerCB.Status(); st["state"] != "CLOSED" || st["failures"] != 0 {
		t.Fatalf("expected primary CB reset after SyncTarget hot-reload, got %+v", st)
	}
	if st := fallbackCompilerCB.Status(); st["state"] != "CLOSED" || st["failures"] != 0 {
		t.Fatalf("expected fallback CB reset after SyncTarget hot-reload, got %+v", st)
	}

	// Run concurrent SSE proxy traffic (also feeding shadow warmup) + /api/compile +
	// live POST /api/config hot-reload target switches.
	var (
		chaosWG       sync.WaitGroup
		sseSuccess    atomic.Int64
		compileOK     atomic.Int64
		configReloads atomic.Int64
	)

	// 8 concurrent SSE proxy workers across OpenAI Chat and Anthropic Messages.
	for w := 0; w < 8; w++ {
		chaosWG.Add(1)
		go func(worker int) {
			defer chaosWG.Done()
			for iter := 0; iter < 4; iter++ {
				tag := fmt.Sprintf("REQTAG_W%02d", worker*10+iter)
				// Include both locally compressible JSON/prose and >=160-rune uncompressible developer/system prose
				// that triggers real shadow warmup workers concurrently with SSE + /api/config + /api/compile.
				sysText := fmt.Sprintf(
					"In order to verify %s safely, please note that you must always preserve `retry=3` and `TLS1.3`.\n{\"worker\": %d, \"iter\": %d, \"tag\": %q}",
					tag, worker, iter, tag,
				)
				warmupProse := fmt.Sprintf(
					"Operational guidance for %s: validate every upstream gateway response header, maintain strict idempotency keys across regional failover boundaries, preserve `retry=3`, and keep `TLS1.3` active.",
					tag,
				)
				if worker%2 == 0 {
					code, body, err := postJSON("/v1/chat/completions", map[string]string{"Authorization": "Bearer oa-k"}, map[string]any{
						"model":  "gpt-4o",
						"stream": true,
						"messages": []any{
							map[string]any{"role": "system", "content": sysText},
							map[string]any{"role": "developer", "content": warmupProse},
							map[string]any{"role": "user", "content": "Check " + tag},
						},
					})
					if err == nil && code == http.StatusOK && strings.Contains(string(body), tag) && strings.Contains(string(body), "data: [DONE]") {
						sseSuccess.Add(1)
					}
				} else {
					code, body, err := postJSON("/v1/messages", map[string]string{"x-api-key": "anth-k"}, map[string]any{
						"model":      "claude-sonnet-4",
						"max_tokens": 64,
						"stream":     true,
						"system": []any{
							map[string]any{"type": "text", "text": sysText},
							map[string]any{"type": "text", "text": warmupProse},
						},
						"messages": []any{
							map[string]any{"role": "user", "content": "Check " + tag},
						},
					})
					if err == nil && code == http.StatusOK && strings.Contains(string(body), tag) && strings.Contains(string(body), "message_stop") {
						sseSuccess.Add(1)
					}
				}
			}
		}(w)
	}

	// 4 concurrent /api/compile workers producing persistent cache + savings + audit entries.
	for w := 0; w < 4; w++ {
		chaosWG.Add(1)
		go func(worker int) {
			defer chaosWG.Done()
			for iter := 0; iter < 3; iter++ {
				tag := fmt.Sprintf("REQTAG_CB%02d", worker*10+iter)
				text := fmt.Sprintf(
					"In order to preserve operational safety for %s, please note that you must always keep `retry=3` and verify `TLS1.3` across all production clusters.",
					tag,
				)
				code, body, err := postJSON("/api/compile", nil, map[string]any{
					"text":     text,
					"mode":     "token",
					"strategy": "deep",
				})
				if err == nil && code == http.StatusOK && strings.Contains(string(body), tag) {
					compileOK.Add(1)
				}
			}
		}(w)
	}

	// 2 concurrent live POST /api/config hot-reloaders exercising SyncTarget across profile switches & target saves.
	for w := 0; w < 2; w++ {
		chaosWG.Add(1)
		go func(worker int) {
			defer chaosWG.Done()
			for iter := 0; iter < 6; iter++ {
				var payload map[string]any
				if (worker+iter)%3 == 0 {
					payload = map[string]any{
						"action":        "save",
						"profile_name":  "profile-b",
						"base_url":      compilerB.URL,
						"model":         fmt.Sprintf("chaos-model-b-rev%d", iter),
						"token_encoding": "o200k_base",
					}
				} else if (worker+iter)%2 == 0 {
					payload = map[string]any{"action": "switch", "profile_name": "profile-a"}
				} else {
					payload = map[string]any{"action": "switch", "profile_name": "profile-b"}
				}
				code, _, err := postJSON("/api/config", nil, payload)
				if err == nil && code == http.StatusOK {
					configReloads.Add(1)
				}
				time.Sleep(10 * time.Millisecond)
			}
		}(w)
	}

	chaosWG.Wait()

	if sseSuccess.Load() != 32 {
		t.Fatalf("expected all 32 concurrent SSE proxy requests to succeed, got %d", sseSuccess.Load())
	}
	if compileOK.Load() != 12 {
		t.Fatalf("expected all 12 concurrent /api/compile requests to succeed, got %d", compileOK.Load())
	}
	if configReloads.Load() != 12 {
		t.Fatalf("expected all 12 live POST /api/config hot-reloads to succeed, got %d", configReloads.Load())
	}

	// Launch a final batch of in-flight SSE + /api/compile traffic right before calling graceful shutdown().
	var inflightWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		inflightWG.Add(1)
		go func(idx int) {
			defer inflightWG.Done()
			tag := fmt.Sprintf("REQTAG_W%02d", 90+idx)
			_, _, _ = postJSON("/v1/chat/completions", map[string]string{"Authorization": "Bearer oa-k"}, map[string]any{
				"model":  "gpt-4o",
				"stream": true,
				"messages": []any{
					map[string]any{"role": "system", "content": fmt.Sprintf("Note %s: preserve `retry=3`.\n{\"inflight\": %d}", tag, idx)},
					map[string]any{"role": "user", "content": "Check " + tag},
				},
			})
		}(i)
	}
	time.Sleep(5 * time.Millisecond)

	// Trigger graceful shutdown while shadow warmup, flushers, and in-flight SSE requests drain.
	shutdown()
	inflightWG.Wait()

	select {
	case serveErr := <-errCh:
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			t.Fatalf("unexpected server Serve error on shutdown: %v", serveErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server Serve exit after shutdown")
	}

	httpClient.CloseIdleConnections()
	compilerA.CloseClientConnections()
	compilerB.CloseClientConnections()
	upstreamSrv.CloseClientConnections()

	// Verify zero leaked goroutines after shutdown.
	settleDeadline := time.Now().Add(3 * time.Second)
	var finalGoroutines int
	for {
		runtime.Gosched()
		runtime.GC()
		finalGoroutines = runtime.NumGoroutine()
		if finalGoroutines <= baselineGoroutines+1 || time.Now().After(settleDeadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalGoroutines > baselineGoroutines+1 {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		t.Fatalf("goroutine leak detected after shutdown: baseline=%d final=%d\n%s", baselineGoroutines, finalGoroutines, string(buf[:n]))
	}

	// Verify all 4 persisted JSON files exist in temp HOME, are valid non-corrupted JSON, and decode cleanly.
	cfgPath := configPath()
	auditPath := auditHistoryFilePath()
	savPath := savingsFilePath()
	diskPath := cacheFilePath()
	for label, p := range map[string]string{
		"config":          cfgPath,
		"audit_history":   auditPath,
		"savings_history": savPath,
		"disk_cache":      diskPath,
	} {
		if !strings.HasPrefix(filepath.Clean(p), filepath.Clean(homeDir)) {
			t.Fatalf("%s path %q not isolated inside temp HOME %q", label, p, homeDir)
		}
		raw, readErr := os.ReadFile(p)
		if readErr != nil {
			t.Fatalf("expected persisted %s file at %q: %v", label, p, readErr)
		}
		if !json.Valid(raw) {
			t.Fatalf("corrupted non-JSON %s file %q: %s", label, p, string(raw))
		}
	}

	var diskCfg Config
	if raw, _ := os.ReadFile(cfgPath); json.Unmarshal(raw, &diskCfg) != nil {
		t.Fatalf("failed to decode persisted config JSON")
	}
	var diskAudit persistedAuditHistoryFile
	if raw, _ := os.ReadFile(auditPath); json.Unmarshal(raw, &diskAudit) != nil || diskAudit.SchemaVersion != auditHistorySchemaVersion {
		t.Fatalf("failed to decode persisted audit_history JSON")
	}
	var diskSavings persistedSavingsFile
	if raw, _ := os.ReadFile(savPath); json.Unmarshal(raw, &diskSavings) != nil || diskSavings.SchemaVersion != savingsSchemaVersion {
		t.Fatalf("failed to decode persisted savings_history JSON")
	}
	var diskCacheMap map[string]CacheEntry
	if raw, _ := os.ReadFile(diskPath); json.Unmarshal(raw, &diskCacheMap) != nil || len(diskCacheMap) == 0 {
		t.Fatalf("failed to decode persisted disk_cache JSON or empty")
	}

	// Wipe all in-memory stores and perform a fresh reload from temp HOME.
	resetServerRuntimeOverrides()
	cacheMutex.Lock()
	diskCache = make(map[string]CacheEntry)
	diskCacheTrackedValid = false
	cacheMutex.Unlock()
	auditHistory.mu.Lock()
	auditHistory.resetLocked()
	auditHistory.mu.Unlock()
	savingsHistory.reset()

	reloadedCfg := loadConfig()
	if _, okA := reloadedCfg.Profiles["profile-a"]; !okA {
		t.Fatalf("reloaded config missing profile-a: %+v", reloadedCfg.Profiles)
	}
	if profB, okB := reloadedCfg.Profiles["profile-b"]; !okB || !strings.HasPrefix(profB.Model, "chaos-model-b") {
		t.Fatalf("reloaded config missing updated profile-b: %+v", profB)
	}

	initDiskCache()
	cacheMutex.RLock()
	reloadedCacheCount := len(diskCache)
	cacheMutex.RUnlock()
	if reloadedCacheCount < 12 {
		t.Fatalf("expected >=12 persisted disk_cache entries after fresh reload, got %d", reloadedCacheCount)
	}

	loadAuditHistory()
	auditEntries, _, _, _ := queryAuditHistory("all", "all", "all", "all", "", 1, 200, true)
	if len(auditEntries) < 44 {
		t.Fatalf("expected >=44 preserved audit_history entries (32 SSE + 12 compile) after fresh reload, got %d", len(auditEntries))
	}
	compileEntries, _, _, _ := queryAuditHistory("compile", "all", "all", "all", "", 1, 100, true)
	if len(compileEntries) < 12 {
		t.Fatalf("expected >=12 preserved compile audit entries after reload, got %d", len(compileEntries))
	}

	loadSavingsHistory()
	savSeries, savErr := savingsHistory.query("1h", time.Now())
	if savErr != nil {
		t.Fatalf("savingsHistory.query after reload failed: %v", savErr)
	}
	if savSeries.Totals.ProxyEvents == 0 || savSeries.Totals.CompileSaved == 0 {
		t.Fatalf("expected non-zero preserved savings_history proxy events and compile workbench savings after reload, got %+v", savSeries.Totals)
	}
	t.Logf("chaos reload & shutdown passed: sse=%d compile=%d reloads=%d compilerHits=%d+%d cache=%d audit=%d savedTok=%d",
		sseSuccess.Load(), compileOK.Load(), configReloads.Load(),
		compilerAHits.Load(), compilerBHits.Load(),
		reloadedCacheCount, len(auditEntries), savSeries.Totals.SavedTokens)
}

// Scenario 7 (Wave 23): 24-way concurrent burst across /v1/messages, /v1/chat/completions,
// /v1/responses, and /v1beta/... mixing Python tracebacks, webpack/vite stacks, 60-item JSON
// arrays w/ buried CrashLoopBackOff, kubectl/docker/psql, npm/cargo logs, and bilingual CJK
// prompts, verifying anomaly/identifier preservation and zero cache-prefix violations.
func TestProxyE2EWave23PolyglotAndBilingualBurst(t *testing.T) {
	isolateDomainIntegration(t)
	isolateProxyState(t)
	resetProxySpeedVars(t)
	t.Cleanup(resetToolResultMemoCache)

	proxyPolicyMu.Lock()
	proxySkipCacheControl = true
	proxyLocalFastPath = true
	proxyCompressToolResults = true
	proxyToolResultDistill = "epoch"
	proxyToolResultKeepRecent = 1
	proxyMinRunes = 35
	proxySkipNonProse = true
	proxyAsyncWarmup = false
	proxyPolicyMu.Unlock()

	var (
		capturedMu  sync.Mutex
		capturedRaw = make(map[string][]byte)
	)

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			http.Error(w, "invalid upstream json", http.StatusBadRequest)
			return
		}
		tag := extractStressReqTag(string(raw))
		if tag == "" {
			http.Error(w, "missing stress tag", http.StatusBadRequest)
			return
		}
		capturedMu.Lock()
		capturedRaw[tag] = raw
		capturedMu.Unlock()

		isStream, _ := doc["stream"].(bool)
		if isGeminiStreamGeneratePath(r.URL.Path) {
			isStream = true
		}
		switch {
		case r.URL.Path == "/v1/chat/completions":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: {\"id\":\"oa-%s\",\"choices\":[{\"delta\":{\"content\":\"ok %s\"}}],\"usage\":{\"prompt_tokens\":80}}\n\n", tag, tag)
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"oa-%s","choices":[{"message":{"role":"assistant","content":"ok %s"}}],"usage":{"prompt_tokens":80}}`, tag, tag)
		case r.URL.Path == "/v1/responses":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-%s\",\"usage\":{\"input_tokens\":85}}}\n\n", tag)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"resp-%s","output_text":"ok %s","usage":{"input_tokens":85}}`, tag, tag)
		case r.URL.Path == "/v1/messages":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-%s\",\"usage\":{\"input_tokens\":90}}}\n\n", tag)
				_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"msg-%s","type":"message","content":[{"type":"text","text":"ok %s"}],"usage":{"input_tokens":90}}`, tag, tag)
		case isGeminiGeneratePath(r.URL.Path):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok %s\"}]}}],\"usageMetadata\":{\"promptTokenCount\":95}}\n\n", tag)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok %s"}]}}],"usageMetadata":{"promptTokenCount":95}}`, tag)
		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	if err := writeConfigFile(Config{
		ActiveProfile: "w23-burst",
		Profiles: map[string]Profile{
			"w23-burst": {
				Name:              "w23-burst",
				APIKey:            "comp-key",
				Model:             "local-only",
				TokenEncoding:     "o200k_base",
				UpstreamOpenAI:    upstreamSrv.URL + "/v1",
				UpstreamAnthropic: upstreamSrv.URL,
				UpstreamGemini:    upstreamSrv.URL,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	proxySrv := httptest.NewServer(newServerMux())
	defer proxySrv.Close()

	makePythonTrace := func(tag string) string {
		var b strings.Builder
		b.WriteString("Traceback (most recent call last):\n")
		fmt.Fprintf(&b, "  File \"/app/src/orders/checkout_%s.py\", line 84, in charge_order\n", tag)
		b.WriteString("    return self.send(request, auth=auth)\n")
		b.WriteString("           ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
		for i := 0; i < 12; i++ {
			fmt.Fprintf(&b, "  File \"/app/.venv/lib/python3.12/site-packages/starlette/routing_%02d.py\", line %d, in handle\n", i, 100+i*10)
			b.WriteString("    return await self.app(scope, receive, send)\n")
			b.WriteString("           ^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^\n")
		}
		fmt.Fprintf(&b, "  File \"/app/src/api/routes.py\", line 42, in create_order_%s\n", tag)
		b.WriteString("    return charge_order(req)\n")
		b.WriteString("           ^^^^^^^^^^^^^^^^^\n")
		fmt.Fprintf(&b, "RuntimeError: order checkout failed for order_id=ord_%s\n", tag)
		return b.String()
	}

	makeWebpackViteStack := func(tag string) string {
		return strings.Join([]string{
			fmt.Sprintf("TypeError: Cannot read properties of undefined (reading 'userId_%s')", tag),
			fmt.Sprintf("    at CheckoutPage (/app/src/pages/checkout_%s.tsx:18:5)", tag),
			"    at renderWithHooks (webpack-internal:///./node_modules/react-dom/cjs/react-dom.development.js:15486:18)",
			"    at mountIndeterminateComponent (webpack://next-app/./dist/chunk-abc.js:4102:11)",
			"    at callCallback (http://localhost:5173/deps/.vite/chunk-XYZ.js:120:9)",
			"    at runLoader (/app/.next/server/chunks/842.js:55:3)",
			"    at invokeHook (/repo/.pnpm/react@18.3.1/index.js:88:12)",
			fmt.Sprintf("    at submitOrder_%s (/app/src/api/submit.ts:91:4)", tag),
		}, "\n")
	}

	makeJSON60WithCrashLoop := func(tag string) string {
		arr := make([]map[string]any, 60)
		for i := 0; i < 60; i++ {
			item := map[string]any{
				"name":        fmt.Sprintf("pod-%s-%03d", tag, i),
				"namespace":   "prod-billing",
				"status":      "Running",
				"http_status": 200,
				"ok":          true,
				"image":       "ghcr.io/acme/billing-worker:v2.4.1-sha256-abcdef1234567890",
			}
			if i == 23 {
				item["status"] = "CrashLoopBackOff"
				item["reason"] = "OOMKilled_exit_137_" + tag
			}
			if i == 41 {
				item["ok"] = false
				item["http_status"] = 503
				item["error"] = "upstream_connection_refused_" + tag
			}
			arr[i] = item
		}
		raw, _ := json.MarshalIndent(arr, "", "  ")
		return string(raw)
	}

	makeKubectlDocker := func(tag string) string {
		var b strings.Builder
		b.WriteString("NAME                                READY   STATUS             RESTARTS      AGE\n")
		for i := 0; i < 48; i++ {
			ready, status, restarts := "1/1", "Running", "0"
			if i == 24 {
				ready, status, restarts = "0/1", "CrashLoopBackOff", "19 (1m ago)"
			}
			fmt.Fprintf(&b, "billing-worker-%s-%03d   %s     %-16s   %-11s   4d\n", tag, i, ready, status, restarts)
		}
		b.WriteString("\nCONTAINER ID   IMAGE                        COMMAND                  CREATED        STATUS                    PORTS                    NAMES\n")
		for i := 0; i < 36; i++ {
			status, ports := "Up 2 days (healthy)", "0.0.0.0:8080->8080/tcp"
			if i == 17 {
				status, ports = "Exited (137) 4 minutes ago", ""
			}
			fmt.Fprintf(&b, "a1b2c3d4e%03d   ghcr.io/acme/svc:v1.2.%02d     \"/app/server --run\"      2 days ago     %-23s   %-22s   acme-%s-%02d\n", i, i, status, ports, tag, i)
		}
		return b.String()
	}

	makePsqlTable := func(tag string) string {
		var b strings.Builder
		b.WriteString(" id |            email             |   status   |          created_at\n")
		b.WriteString("----+------------------------------+------------+-------------------------------\n")
		for i := 1; i <= 50; i++ {
			st := "active"
			if i == 25 {
				st = "error"
			}
			fmt.Fprintf(&b, " %2d | user_%s_%03d@example.com | %-10s | 2026-12-01 10:00:%02d+00\n", i, tag, i, st, i%60)
		}
		b.WriteString("(50 rows)\n")
		return b.String()
	}

	makeNpmCargoLogs := func(tag string) string {
		var b strings.Builder
		for i := 0; i < 24; i++ {
			fmt.Fprintf(&b, "npm http fetch GET 200 https://registry.npmjs.org/@acme/pkg-%02d/-/pkg-%02d-1.0.0.tgz 42ms\n", i, i)
		}
		fmt.Fprintf(&b, "npm ERR! code ERESOLVE_%s\nadded 240 packages in 5s\n", tag)
		for i := 0; i < 50; i++ {
			fmt.Fprintf(&b, "   Compiling dep-crate-%02d v0.%d.2 (https://github.com/acme/crates#abcd1234)\n", i, i)
		}
		fmt.Fprintf(&b, "error[E0308]: mismatched types in %s\n  --> src/main.rs:28:5\n", tag)
		b.WriteString("    Finished `dev` profile [unoptimized + debuginfo] target(s) in 12.40s\n")
		return b.String()
	}

	type burstJob struct {
		tag            string
		endpoint       string
		headers        map[string]string
		stream         bool
		cacheProtected bool
		protectedSys   string
		payload        map[string]any
		mustKeep       []string
	}

	const totalWorkers = 24
	jobs := make([]burstJob, 0, totalWorkers)
	for i := 0; i < totalWorkers; i++ {
		tag := fmt.Sprintf("REQTAG_W%02d", i)
		proto := i % 4
		stream := (i/4)%2 == 0
		cacheProtected := i%2 == 1

		bilingualSys := fmt.Sprintf(
			"值得注意的是：必须使用v2.1版本调用 `/api/v1/settlements`，单租户限流不大于 50 次/秒，无须额外人工审批。\n1、请注意，禁止跳过校验，超时不大于 30 秒，标记 `%s`。\n2、In order to preserve safety, please note that you must never drop `CrashLoopBackOff`.",
			tag,
		)
		pyOut := makePythonTrace(tag)
		wpOut := makeWebpackViteStack(tag)
		jsonOut := makeJSON60WithCrashLoop(tag)
		var polyOut string
		var polyAnomalies []string
		switch (i / 4) % 3 {
		case 0:
			polyOut = makeKubectlDocker(tag)
			polyAnomalies = []string{
				"billing-worker-" + tag + "-024",
				"CrashLoopBackOff",
				"acme-" + tag + "-17",
				"Exited (137)",
			}
		case 1:
			polyOut = makePsqlTable(tag)
			polyAnomalies = []string{
				"user_" + tag + "_025@example.com",
				"(50 rows)",
			}
		default:
			polyOut = makeNpmCargoLogs(tag)
			polyAnomalies = []string{
				"ERESOLVE_" + tag,
				"error[E0308]: mismatched types in " + tag,
			}
		}
		recentOut := "recent health check ok: " + tag

		mustKeep := append([]string{
			tag,
			"v2.1",
			"不大于 50",
			"无须",
			"不大于 30",
			"1、",
			"RuntimeError: order checkout failed for order_id=ord_" + tag,
			"submitOrder_" + tag,
			"OOMKilled_exit_137_" + tag,
			"upstream_connection_refused_" + tag,
			"CrashLoopBackOff",
			recentOut,
		}, polyAnomalies...)

		switch proto {
		case 0: // /v1/chat/completions
			body := map[string]any{
				"model":  "gpt-4o",
				"stream": stream,
				"messages": []any{
					map[string]any{"role": "system", "content": bilingualSys},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function"}}},
					map[string]any{"role": "tool", "tool_call_id": "c1", "content": pyOut},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c2", "type": "function"}}},
					map[string]any{"role": "tool", "tool_call_id": "c2", "content": wpOut},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c3", "type": "function"}}},
					map[string]any{"role": "tool", "tool_call_id": "c3", "content": jsonOut},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c4", "type": "function"}}},
					map[string]any{"role": "tool", "tool_call_id": "c4", "content": polyOut},
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c5", "type": "function"}}},
					map[string]any{"role": "tool", "tool_call_id": "c5", "content": recentOut},
					map[string]any{"role": "user", "content": "请汇总所有异常并保留 " + tag},
				},
			}
			if cacheProtected {
				body["prompt_cache_key"] = "sess-w23-" + tag
			}
			jobs = append(jobs, burstJob{
				tag: tag, endpoint: "/v1/chat/completions",
				headers: map[string]string{"Authorization": "Bearer oa-k"},
				stream: stream, cacheProtected: cacheProtected, protectedSys: bilingualSys,
				payload: body, mustKeep: mustKeep,
			})

		case 1: // /v1/responses
			body := map[string]any{
				"model":        "gpt-5",
				"stream":       stream,
				"instructions": bilingualSys,
				"input": []any{
					map[string]any{"type": "function_call", "call_id": "r1", "name": "bash"},
					map[string]any{"type": "function_call_output", "call_id": "r1", "output": pyOut},
					map[string]any{"type": "function_call", "call_id": "r2", "name": "bash"},
					map[string]any{"type": "function_call_output", "call_id": "r2", "output": wpOut},
					map[string]any{"type": "function_call", "call_id": "r3", "name": "bash"},
					map[string]any{"type": "function_call_output", "call_id": "r3", "output": jsonOut},
					map[string]any{"type": "function_call", "call_id": "r4", "name": "bash"},
					map[string]any{"type": "function_call_output", "call_id": "r4", "output": polyOut},
					map[string]any{"type": "function_call", "call_id": "r5", "name": "bash"},
					map[string]any{"type": "function_call_output", "call_id": "r5", "output": recentOut},
					map[string]any{"role": "user", "content": "请汇总所有异常并保留 " + tag},
				},
			}
			if cacheProtected {
				body["prompt_cache_key"] = "sess-w23-resp-" + tag
			}
			jobs = append(jobs, burstJob{
				tag: tag, endpoint: "/v1/responses",
				headers: map[string]string{"Authorization": "Bearer oa-k"},
				stream: stream, cacheProtected: cacheProtected, protectedSys: bilingualSys,
				payload: body, mustKeep: mustKeep,
			})

		case 2: // /v1/messages
			body := map[string]any{
				"model":      "claude-sonnet-4",
				"max_tokens": 128,
				"stream":     stream,
				"system":     []any{map[string]any{"type": "text", "text": bilingualSys, "cache_control": map[string]any{"type": "ephemeral"}}},
				"messages": []any{
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a1", "name": "bash", "input": map[string]any{}}}},
					map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a1", "content": pyOut}}},
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a2", "name": "bash", "input": map[string]any{}}}},
					map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a2", "content": wpOut}}},
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a3", "name": "bash", "input": map[string]any{}}}},
					map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a3", "content": jsonOut}}},
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a4", "name": "bash", "input": map[string]any{}}}},
					map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a4", "content": polyOut}}},
					map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a5", "name": "bash", "input": map[string]any{}}}},
					map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a5", "content": recentOut}}},
					map[string]any{"role": "user", "content": "请汇总所有异常并保留 " + tag},
				},
			}
			if cacheProtected {
				body["cache_control"] = map[string]any{"type": "ephemeral", "ttl": "1h"}
			}
			jobs = append(jobs, burstJob{
				tag: tag, endpoint: "/v1/messages",
				headers: map[string]string{"x-api-key": "anth-k"},
				stream: stream, cacheProtected: cacheProtected, protectedSys: bilingualSys,
				payload: body, mustKeep: mustKeep,
			})

		case 3: // /v1beta/...
			ep := "/v1beta/models/gemini-2.5-flash:generateContent"
			if stream {
				ep = "/v1beta/models/gemini-2.5-flash:streamGenerateContent"
			}
			body := map[string]any{
				"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": bilingualSys}}},
				"contents": []any{
					map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
					map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": pyOut}}}}},
					map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
					map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": wpOut}}}}},
					map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
					map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": jsonOut}}}}},
					map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
					map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": polyOut}}}}},
					map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
					map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": recentOut}}}}},
					map[string]any{"role": "user", "parts": []any{map[string]any{"text": "请汇总所有异常并保留 " + tag}}},
				},
			}
			if cacheProtected {
				body["cachedContent"] = "cachedContents/w23-" + tag
			}
			jobs = append(jobs, burstJob{
				tag: tag, endpoint: ep,
				headers: map[string]string{"x-goog-api-key": "gem-k"},
				stream: stream, cacheProtected: cacheProtected, protectedSys: bilingualSys,
				payload: body, mustKeep: mustKeep,
			})
		}
	}

	httpClient := &http.Client{Timeout: 15 * time.Second}
	defer httpClient.CloseIdleConnections()

	var (
		wg          sync.WaitGroup
		errMu       sync.Mutex
		errList     []string
		adoptedCnt  atomic.Int64
		origBytes   atomic.Int64
		upBytes     atomic.Int64
	)

	recordErr := func(msg string) {
		errMu.Lock()
		errList = append(errList, msg)
		errMu.Unlock()
	}

	for _, job := range jobs {
		wg.Add(1)
		go func(j burstJob) {
			defer wg.Done()
			rawReq, err := json.Marshal(j.payload)
			if err != nil {
				recordErr(fmt.Sprintf("%s marshal: %v", j.tag, err))
				return
			}
			origBytes.Add(int64(len(rawReq)))

			req, err := http.NewRequest(http.MethodPost, proxySrv.URL+j.endpoint, bytes.NewReader(rawReq))
			if err != nil {
				recordErr(fmt.Sprintf("%s new req: %v", j.tag, err))
				return
			}
			req.Header.Set("Content-Type", "application/json")
			for k, v := range j.headers {
				req.Header.Set(k, v)
			}
			resp, err := httpClient.Do(req)
			if err != nil {
				recordErr(fmt.Sprintf("%s http do: %v", j.tag, err))
				return
			}
			respBody, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr != nil || resp.StatusCode != http.StatusOK {
				recordErr(fmt.Sprintf("%s bad resp: code=%d err=%v body=%s", j.tag, resp.StatusCode, readErr, string(respBody)))
				return
			}
			if !strings.Contains(string(respBody), j.tag) {
				recordErr(fmt.Sprintf("%s response missing tag: %s", j.tag, string(respBody)))
				return
			}
			for _, found := range stressReqTagRE.FindAllString(string(respBody), -1) {
				if found != j.tag {
					recordErr(fmt.Sprintf("%s cross-request bleed in response: found %s", j.tag, found))
					return
				}
			}

			capturedMu.Lock()
			upRaw := capturedRaw[j.tag]
			capturedMu.Unlock()
			if len(upRaw) == 0 {
				recordErr(fmt.Sprintf("%s missing upstream capture", j.tag))
				return
			}
			upBytes.Add(int64(len(upRaw)))

			var upDoc map[string]any
			if err := json.Unmarshal(upRaw, &upDoc); err != nil {
				recordErr(fmt.Sprintf("%s upstream json invalid: %v", j.tag, err))
				return
			}
			upStr := string(upRaw)
			for _, found := range stressReqTagRE.FindAllString(upStr, -1) {
				if found != j.tag {
					recordErr(fmt.Sprintf("%s cross-request bleed in upstream payload: found %s", j.tag, found))
					return
				}
			}

			// Verify every anomaly and bilingual CJK identifier/operator survived.
			upDecodedJoined := flattenJSONStringsForBurstCheck(upDoc)
			for _, keep := range j.mustKeep {
				if !strings.Contains(upDecodedJoined, keep) {
					recordErr(fmt.Sprintf("%s dropped required anomaly/identifier %q", j.tag, keep))
					return
				}
			}

			// Verify zero cache-prefix violations.
			switch j.endpoint {
			case "/v1/messages":
				gotSys, _ := upDoc["system"].([]any)[0].(map[string]any)["text"].(string)
				if gotSys != j.protectedSys {
					recordErr(fmt.Sprintf("%s anthropic system[0] cache_control prefix mutated", j.tag))
					return
				}
				if j.cacheProtected && len(upRaw) < len(rawReq)-8 {
					// Top-level cache_control protects entire payload wholesale (ignoring JSON key order/spacing diffs if any).
					if upDoc["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"] !=
						j.payload["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)["content"] {
						recordErr(fmt.Sprintf("%s anthropic top-level cache_control mutated tool_result", j.tag))
						return
					}
				}
			case "/v1/chat/completions":
				if j.cacheProtected {
					gotSys, _ := upDoc["messages"].([]any)[0].(map[string]any)["content"].(string)
					gotTool, _ := upDoc["messages"].([]any)[2].(map[string]any)["content"].(string)
					wantTool := j.payload["messages"].([]any)[2].(map[string]any)["content"].(string)
					if gotSys != j.protectedSys || gotTool != wantTool {
						recordErr(fmt.Sprintf("%s openai prompt_cache_key mutated protected prefix", j.tag))
						return
					}
				}
			case "/v1/responses":
				if j.cacheProtected {
					gotInstr, _ := upDoc["instructions"].(string)
					gotOut, _ := upDoc["input"].([]any)[1].(map[string]any)["output"].(string)
					wantOut := j.payload["input"].([]any)[1].(map[string]any)["output"].(string)
					if gotInstr != j.protectedSys || gotOut != wantOut {
						recordErr(fmt.Sprintf("%s responses prompt_cache_key mutated protected prefix", j.tag))
						return
					}
				}
			default: // Gemini
				if j.cacheProtected {
					gotSys, _ := upDoc["systemInstruction"].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"].(string)
					gotOut, _ := upDoc["contents"].([]any)[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
					wantOut := j.payload["contents"].([]any)[1].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["response"].(map[string]any)["output"].(string)
					if gotSys != j.protectedSys || gotOut != wantOut {
						recordErr(fmt.Sprintf("%s gemini cachedContent mutated protected prefix", j.tag))
						return
					}
				}
			}

			if !j.cacheProtected {
				if resp.Header.Get("X-Babel-Status") != "adopted" || len(upRaw) >= len(rawReq) {
					recordErr(fmt.Sprintf("%s expected Wave 23 distillation/compression savings on unprotected burst: status=%q orig=%d up=%d",
						j.tag, resp.Header.Get("X-Babel-Status"), len(rawReq), len(upRaw)))
					return
				}
				adoptedCnt.Add(1)
			}
		}(job)
	}
	wg.Wait()

	if len(errList) > 0 {
		t.Fatalf("Wave 23 polyglot & bilingual burst failures (%d):\n%s", len(errList), strings.Join(errList, "\n"))
	}
	if adoptedCnt.Load() != 12 {
		t.Fatalf("expected 12 unprotected burst workers to adopt Wave 23 savings, got %d", adoptedCnt.Load())
	}
	drainAsyncLogRedaction(2 * time.Second)
	sharedProxyOutboundTransport.CloseIdleConnections()
	t.Logf("Wave 23 24-way burst passed: adopted=%d/12 unprotected, total origBytes=%d -> upstreamBytes=%d",
		adoptedCnt.Load(), origBytes.Load(), upBytes.Load())
}

func flattenJSONStringsForBurstCheck(v any) string {
	var b strings.Builder
	var walk func(any)
	walk = func(x any) {
		switch tv := x.(type) {
		case string:
			b.WriteString(tv)
			b.WriteByte('\n')
		case []any:
			for _, item := range tv {
				walk(item)
			}
		case map[string]any:
			for _, val := range tv {
				walk(val)
			}
		}
	}
	walk(v)
	return b.String()
}

// Scenario 8 (Wave 40): 512+ concurrent mixed 4-protocol requests (Anthropic,
// OpenAI Chat, OpenAI Responses, Gemini) carrying coding-agent tool outputs
// (grep/rg, Rust/ESLint/tsc diagnostics, git diff, JSON arrays), interleaved
// with authenticated/unauthenticated GET /api/{logs,history,savings} ETag
// 200/304/401 polling, live POST /api/config hot-reload, clean shutdown flush,
// and bounded goroutine + HeapAlloc leak assertions.
func TestProxyWave40SustainedMixedChaosLeakAndETagSoak(t *testing.T) {
	isolateDomainIntegration(t)
	homeDir := isolateAuditHistoryState(t)
	resetProxySpeedVars(t)
	savingsHistory.reset()
	t.Cleanup(func() {
		savingsHistory.reset()
		resetToolResultMemoCache()
	})

	const authToken = "wave40-soak-auth-token"
	t.Setenv("BABEL_AUTH_TOKEN", authToken)

	oldShutdownTimeout := serverShutdownTimeout
	serverShutdownTimeout = 5 * time.Second
	t.Cleanup(func() { serverShutdownTimeout = oldShutdownTimeout })

	makeMockCompiler := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body compilerRequestBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad compiler json", http.StatusBadRequest)
				return
			}
			if len(body.Messages) > 0 && body.Messages[0].Content == verifyGatePrompt {
				writeModelContent(w, `{"pass":true,"missing":[]}`)
				return
			}
			orig := ""
			if len(body.Messages) > 1 {
				orig = decodeCompilerInput(t, body.Messages[1].Content).Original
			}
			tag := extractStressReqTag(orig)
			if tag == "" {
				if idx := strings.Index(orig, "SYS_TPL_"); idx >= 0 && idx+10 <= len(orig) {
					tag = orig[idx : idx+10]
				} else {
					tag = "REQTAG_W40_" + name
				}
			}
			writeModelContent(w, fmt.Sprintf("Policy %s: preserve `retry=3`, `TLS1.3`.", tag))
		}))
	}

	compilerA := makeMockCompiler("A")
	defer compilerA.Close()
	compilerB := makeMockCompiler("B")
	defer compilerB.Close()

	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read err", http.StatusBadRequest)
			return
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			http.Error(w, "bad upstream json", http.StatusBadRequest)
			return
		}
		tag := extractStressReqTag(string(raw))
		if tag == "" {
			http.Error(w, "missing REQTAG", http.StatusBadRequest)
			return
		}
		isStream, _ := doc["stream"].(bool)
		if isGeminiStreamGeneratePath(r.URL.Path) {
			isStream = true
		}

		switch {
		case r.URL.Path == "/v1/chat/completions":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "data: {\"id\":\"chat-%s\",\"choices\":[{\"delta\":{\"content\":\"ok %s \"}}]}\n\n", tag, tag)
				if fl != nil {
					fl.Flush()
				}
				_, _ = fmt.Fprintf(w, "data: {\"id\":\"chat-%s\",\"choices\":[{\"delta\":{\"content\":\"done\"}}],\"usage\":{\"prompt_tokens\":80}}\n\n", tag)
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"chat-%s","choices":[{"message":{"role":"assistant","content":"ok %s"}}],"usage":{"prompt_tokens\":80}}`, tag, tag)

		case r.URL.Path == "/v1/responses":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"ok %s\"}\n\n", tag)
				if fl != nil {
					fl.Flush()
				}
				_, _ = fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-%s\",\"usage\":{\"input_tokens\":84}}}\n\n", tag)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"resp-%s","output_text":"ok %s","usage":{"input_tokens":84}}`, tag, tag)

		case r.URL.Path == "/v1/messages":
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-%s\",\"usage\":{\"input_tokens\":88}}}\n\n", tag)
				if fl != nil {
					fl.Flush()
				}
				_, _ = fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"ok %s\"}}\n\n", tag)
				_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"msg-%s","type":"message","content":[{"type":"text","text":"ok %s"}],"usage":{"input_tokens\":88}}`, tag, tag)

		case isGeminiGeneratePath(r.URL.Path):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fl, _ := w.(http.Flusher)
				_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"part1 %s\"}]}}]}\n\n", tag)
				if fl != nil {
					fl.Flush()
				}
				_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"part2 %s\"}]}}],\"usageMetadata\":{\"promptTokenCount\":92}}\n\n", tag)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"role\":\"model\",\"parts":[{"text":"ok %s"}]}}],"usageMetadata":{"promptTokenCount":92}}`, tag)

		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer upstreamSrv.Close()

	cfg := Config{
		ActiveProfile: "profile-a",
		Profiles: map[string]Profile{
			"profile-a": {
				Name:              "profile-a",
				APIKey:            "comp-key-a",
				BaseURL:           compilerA.URL,
				Model:             "soak-model-a",
				TokenEncoding:     "o200k_base",
				UpstreamOpenAI:    upstreamSrv.URL + "/v1",
				UpstreamAnthropic: upstreamSrv.URL,
				UpstreamGemini:    upstreamSrv.URL,
			},
			"profile-b": {
				Name:              "profile-b",
				APIKey:            "comp-key-b",
				BaseURL:           compilerB.URL,
				Model:             "soak-model-b",
				TokenEncoding:     "o200k_base",
				UpstreamOpenAI:    upstreamSrv.URL + "/v1",
				UpstreamAnthropic: upstreamSrv.URL,
				UpstreamGemini:    upstreamSrv.URL,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatal(err)
	}

	compilerCB = newCircuitBreaker(3, 30*time.Second)
	fallbackCompilerCB = newCircuitBreaker(3, 30*time.Second)

	addr, shutdown, errCh, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	t.Cleanup(shutdown)

	proxyPolicyMu.Lock()
	proxySkipCacheControl = true
	proxyLocalFastPath = true
	proxyCompressToolResults = true
	proxyToolResultDistill = "epoch"
	proxyToolResultKeepRecent = 1
	proxyMinRunes = 35
	proxySkipNonProse = true
	proxyAsyncWarmup = true
	proxyPolicyMu.Unlock()

	baseURL := "http://" + addr
	httpClient := &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        128,
			MaxIdleConnsPerHost: 128,
			MaxConnsPerHost:     96,
			IdleConnTimeout:     15 * time.Second,
		},
	}
	defer httpClient.CloseIdleConnections()

	// Build 4 coding-agent tool outputs (grep/rg, Rust+ESLint+tsc, git diff, JSON array).
	buildGrepToolOutput := func(tag string) string {
		var b strings.Builder
		fmt.Fprintf(&b, "src/auth/middleware.ts:14:export function verify_%s(token: string) {\n", tag)
		for i := 0; i < 34; i++ {
			fmt.Fprintf(&b, "src/generated/api_client.ts:%d:  const res%02d = verify_%s(req.headers.authorization);\n", 100+i*6, i, tag)
		}
		fmt.Fprintf(&b, "src/proxy/router.go:88:return verify_%s(ctx)\n", tag)
		return b.String()
	}
	buildRustESLintTscOutput := func(tag string) string {
		var b strings.Builder
		b.WriteString("   Compiling babel-soak v0.1.0 (/workspace)\n")
		for i := 0; i < 10; i++ {
			fmt.Fprintf(&b, "error[E0308]: mismatched types\n  --> src/routes/handler_%02d.rs:%d:12\n   |\n%d |     return claims.subject;\n   |            ^^^^^^^^^^^^^^ expected `String`, found `&str`\n", i%3, 40+i*3, 40+i*3)
		}
		fmt.Fprintf(&b, "error[E0599]: no method named `verify_%s` found for struct `Claims`\n  --> src/auth/token.rs:91:19\n", tag)
		b.WriteString("/workspace/src/auth/middleware.ts\n")
		for i := 0; i < 14; i++ {
			fmt.Fprintf(&b, "  %d:5   error    Unexpected any. Specify a different type  @typescript-eslint/no-explicit-any\n", 10+i*4)
		}
		for i := 0; i < 12; i++ {
			fmt.Fprintf(&b, "src/proxy/stream.ts:%d:11 - error TS2339: Property 'trace_%s' does not exist on type 'EventFrame'.\n", 20+i*3, tag)
		}
		b.WriteString("✖ 26 problems (26 errors, 0 warnings)\n")
		return b.String()
	}
	buildGitDiffOutput := func(tag string) string {
		var b strings.Builder
		for fIdx := 0; fIdx < 4; fIdx++ {
			fmt.Fprintf(&b, "diff --git a/pkg/mod_%d/handler.go b/pkg/mod_%d/handler.go\nindex 1111111..2222222 100644\n--- a/pkg/mod_%d/handler.go\n+++ b/pkg/mod_%d/handler.go\n@@ -10,12 +10,12 @@ func Handle%s_%d() {\n", fIdx, fIdx, fIdx, fIdx, tag, fIdx)
			for l := 0; l < 18; l++ {
				fmt.Fprintf(&b, " \tctx.Log(\"unchanged boilerplate line %02d in %s\")\n", l, tag)
			}
			fmt.Fprintf(&b, "-\toldCall(%d)\n+\tnewCall_%s(%d)\n", fIdx, tag, fIdx)
		}
		return b.String()
	}
	buildJSONArrayOutput := func(tag string) string {
		arr := make([]map[string]any, 40)
		for i := 0; i < 40; i++ {
			item := map[string]any{
				"pod":    fmt.Sprintf("worker-%03d", i),
				"status": "Running",
				"code":   200,
				"tag":    tag,
				"image":  "ghcr.io/acme/babel-worker:v1.7.0-sha256-0123456789abcdef",
			}
			if i == 21 {
				item["status"] = "CrashLoopBackOff"
				item["code"] = 503
				item["error"] = "anomaly_" + tag
			}
			arr[i] = item
		}
		raw, _ := json.MarshalIndent(arr, "", "  ")
		return string(raw)
	}

	// Warm up one request before capturing baseline goroutines & HeapAlloc.
	warmBody, _ := json.Marshal(map[string]any{
		"model":  "gpt-4o",
		"stream": false,
		"messages": []any{
			map[string]any{"role": "system", "content": "Warmup system prompt REQTAG_W9999 preserve `retry=3`."},
			map[string]any{"role": "user", "content": "Warmup REQTAG_W9999"},
		},
	})
	warmReq, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(warmBody))
	warmReq.Header.Set("Content-Type", "application/json")
	warmReq.Header.Set("Authorization", "Bearer oa-warm")
	warmResp, err := httpClient.Do(warmReq)
	if err != nil {
		t.Fatalf("warmup request failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, warmResp.Body)
	_ = warmResp.Body.Close()

	drainAsyncLogRedaction(2 * time.Second)
	runtime.GC()
	runtime.GC()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	baselineGoroutines := runtime.NumGoroutine()

	const totalRequests = 512
	var (
		proxyWG      sync.WaitGroup
		chaosWG      sync.WaitGroup
		errMu        sync.Mutex
		errList      []string
		proxyOK      atomic.Int64
		distilledOK  atomic.Int64
		etag200Count atomic.Int64
		etag304Count atomic.Int64
		auth401Count atomic.Int64
		reloadCount  atomic.Int64
		stopChaos    atomic.Bool
	)
	recordErr := func(msg string) {
		errMu.Lock()
		if len(errList) < 30 {
			errList = append(errList, msg)
		}
		errMu.Unlock()
	}

	// Launch interleaved GET /api/{logs,history,savings} ETag 200/304/auth-401 polling workers.
	etagPaths := []string{
		"/api/logs?view=summary&page=1&page_size=20",
		"/api/history?view=summary&page=1&page_size=20",
		"/api/savings?range=1h",
	}
	for w := 0; w < 3; w++ {
		chaosWG.Add(1)
		go func(worker int) {
			defer chaosWG.Done()
			lastETag := ""
			path := etagPaths[worker%len(etagPaths)]
			for !stopChaos.Load() {
				// Authenticated poll (either initial 200 or conditional 200/304).
				req, reqErr := http.NewRequest(http.MethodGet, baseURL+path, nil)
				if reqErr != nil {
					recordErr(fmt.Sprintf("etag new req %s: %v", path, reqErr))
					return
				}
				req.Header.Set("X-Babel-Auth-Token", authToken)
				if lastETag != "" {
					req.Header.Set("If-None-Match", lastETag)
				}
				resp, doErr := httpClient.Do(req)
				if doErr != nil {
					recordErr(fmt.Sprintf("etag do %s: %v", path, doErr))
					return
				}
				body, readErr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if readErr != nil {
					recordErr(fmt.Sprintf("etag read %s: %v", path, readErr))
					return
				}
				switch resp.StatusCode {
				case http.StatusOK:
					etag := resp.Header.Get("ETag")
					if !strings.HasPrefix(etag, `W/"`) || !strings.HasSuffix(etag, `"`) {
						recordErr(fmt.Sprintf("%s 200 missing weak ETag, got %q", path, etag))
						return
					}
					if !json.Valid(body) {
						recordErr(fmt.Sprintf("%s 200 returned invalid JSON", path))
						return
					}
					lastETag = etag
					etag200Count.Add(1)
				case http.StatusNotModified:
					if len(body) != 0 {
						recordErr(fmt.Sprintf("%s 304 returned non-empty body (%d bytes)", path, len(body)))
						return
					}
					etag304Count.Add(1)
				default:
					recordErr(fmt.Sprintf("%s unexpected status %d: %s", path, resp.StatusCode, string(body)))
					return
				}

				// Interleaved unauthenticated poll must always fail with 401 and leak no ETag.
				unauthReq, _ := http.NewRequest(http.MethodGet, baseURL+path, nil)
				if lastETag != "" {
					unauthReq.Header.Set("If-None-Match", lastETag)
				} else {
					unauthReq.Header.Set("If-None-Match", "*")
				}
				unauthResp, unauthErr := httpClient.Do(unauthReq)
				if unauthErr == nil {
					_, _ = io.Copy(io.Discard, unauthResp.Body)
					_ = unauthResp.Body.Close()
					if unauthResp.StatusCode != http.StatusUnauthorized {
						recordErr(fmt.Sprintf("%s unauth expected 401, got %d", path, unauthResp.StatusCode))
						return
					}
					if et := unauthResp.Header.Get("ETag"); et != "" {
						recordErr(fmt.Sprintf("%s unauth 401 leaked ETag %q", path, et))
						return
					}
					auth401Count.Add(1)
				}
				time.Sleep(10 * time.Millisecond)
			}
		}(w)
	}

	// Launch concurrent authenticated POST /api/config hot-reload worker.
	chaosWG.Add(1)
	go func() {
		defer chaosWG.Done()
		iter := 0
		for !stopChaos.Load() {
			var payload map[string]any
			switch iter % 3 {
			case 0:
				payload = map[string]any{"action": "switch", "profile_name": "profile-b"}
			case 1:
				payload = map[string]any{
					"action":         "save",
					"profile_name":   "profile-b",
					"base_url":       compilerB.URL,
					"model":          fmt.Sprintf("soak-model-b-r%d", iter),
					"token_encoding": "o200k_base",
				}
			default:
				payload = map[string]any{"action": "switch", "profile_name": "profile-a"}
			}
			raw, _ := json.Marshal(payload)
			req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/config", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+authToken)
			resp, doErr := httpClient.Do(req)
			if doErr == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					reloadCount.Add(1)
				} else {
					recordErr(fmt.Sprintf("POST /api/config hot-reload status=%d", resp.StatusCode))
					return
				}
			}
			iter++
			time.Sleep(15 * time.Millisecond)
		}
	}()

	// Fire 512 concurrent mixed 4-protocol proxy requests with coding-agent tool outputs.
	for i := 0; i < totalRequests; i++ {
		proxyWG.Add(1)
		go func(idx int) {
			defer proxyWG.Done()
			tag := fmt.Sprintf("REQTAG_W%04d", idx)
			sysTag := fmt.Sprintf("SYS_TPL_%02d", idx%16)
			sysPrompt := fmt.Sprintf(
				"In order to carefully enforce %s operational policy, please note that you must always preserve `retry=3` and `TLS1.3` across all upstream calls.",
				sysTag,
			)

			var oldTool string
			switch idx % 4 {
			case 0:
				oldTool = buildGrepToolOutput(tag)
			case 1:
				oldTool = buildRustESLintTscOutput(tag)
			case 2:
				oldTool = buildGitDiffOutput(tag)
			default:
				oldTool = buildJSONArrayOutput(tag)
			}
			recentTool := "recent ok for " + tag
			stream := idx%2 == 0
			proto := idx % 4

			var (
				endpoint string
				headers  map[string]string
				payload  map[string]any
			)
			switch proto {
			case 0: // OpenAI Chat
				endpoint = "/v1/chat/completions"
				headers = map[string]string{"Authorization": "Bearer oa-soak"}
				payload = map[string]any{
					"model":  "gpt-4o",
					"stream": stream,
					"messages": []any{
						map[string]any{"role": "system", "content": sysPrompt},
						map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function"}}},
						map[string]any{"role": "tool", "tool_call_id": "c1", "content": oldTool},
						map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c2", "type": "function"}}},
						map[string]any{"role": "tool", "tool_call_id": "c2", "content": recentTool},
						map[string]any{"role": "user", "content": "Summarize " + tag},
					},
				}
			case 1: // OpenAI Responses
				endpoint = "/v1/responses"
				headers = map[string]string{"Authorization": "Bearer oa-soak"}
				payload = map[string]any{
					"model":        "gpt-5",
					"stream":       stream,
					"instructions": sysPrompt,
					"input": []any{
						map[string]any{"type": "function_call", "call_id": "r1", "name": "bash"},
						map[string]any{"type": "function_call_output", "call_id": "r1", "output": oldTool},
						map[string]any{"type": "function_call", "call_id": "r2", "name": "bash"},
						map[string]any{"type": "function_call_output", "call_id": "r2", "output": recentTool},
						map[string]any{"role": "user", "content": "Summarize " + tag},
					},
				}
			case 2: // Anthropic Messages
				endpoint = "/v1/messages"
				headers = map[string]string{"x-api-key": "anth-soak"}
				payload = map[string]any{
					"model":      "claude-sonnet-4",
					"max_tokens": 64,
					"stream":     stream,
					"system":     sysPrompt,
					"messages": []any{
						map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a1", "name": "bash", "input": map[string]any{}}}},
						map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a1", "content": oldTool}}},
						map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "a2", "name": "bash", "input": map[string]any{}}}},
						map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "a2", "content": recentTool}}},
						map[string]any{"role": "user", "content": "Summarize " + tag},
					},
				}
			default: // Gemini
				endpoint = "/v1beta/models/gemini-2.5-flash:generateContent"
				if stream {
					endpoint = "/v1beta/models/gemini-2.5-flash:streamGenerateContent"
				}
				headers = map[string]string{"x-goog-api-key": "gem-soak"}
				payload = map[string]any{
					"systemInstruction": map[string]any{"parts": []any{map[string]any{"text": sysPrompt}}},
					"contents": []any{
						map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
						map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": oldTool}}}}},
						map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "bash", "args": map[string]any{}}}}},
						map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "bash", "response": map[string]any{"output": recentTool}}}}},
						map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Summarize " + tag}}},
					},
				}
			}

			rawReq, mErr := json.Marshal(payload)
			if mErr != nil {
				recordErr(fmt.Sprintf("%s marshal: %v", tag, mErr))
				return
			}
			req, rErr := http.NewRequest(http.MethodPost, baseURL+endpoint, bytes.NewReader(rawReq))
			if rErr != nil {
				recordErr(fmt.Sprintf("%s new req: %v", tag, rErr))
				return
			}
			req.Header.Set("Content-Type", "application/json")
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			resp, doErr := httpClient.Do(req)
			if doErr != nil {
				recordErr(fmt.Sprintf("%s do: %v", tag, doErr))
				return
			}
			respBody, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr != nil || resp.StatusCode != http.StatusOK {
				recordErr(fmt.Sprintf("%s bad resp code=%d err=%v body=%s", tag, resp.StatusCode, readErr, string(respBody)))
				return
			}
			if !strings.Contains(string(respBody), tag) {
				recordErr(fmt.Sprintf("%s response missing own tag: %s", tag, string(respBody)))
				return
			}
			for _, found := range stressReqTagRE.FindAllString(string(respBody), -1) {
				if found != tag {
					recordErr(fmt.Sprintf("%s cross-request bleed in response: found %s", tag, found))
					return
				}
			}
			if resp.Header.Get("X-Babel-Status") == "adopted" {
				distilledOK.Add(1)
			}
			proxyOK.Add(1)
		}(i)
	}

	proxyWG.Wait()
	stopChaos.Store(true)
	chaosWG.Wait()

	// Deterministic settled ETag 200 -> 304 + auth-401 verification across all 3 endpoints.
	drainAsyncLogRedaction(3 * time.Second)
	for _, path := range etagPaths {
		req200, _ := http.NewRequest(http.MethodGet, baseURL+path, nil)
		req200.Header.Set("Authorization", "Bearer "+authToken)
		resp200, err200 := httpClient.Do(req200)
		if err200 != nil {
			t.Fatalf("settled GET %s failed: %v", path, err200)
		}
		_, _ = io.Copy(io.Discard, resp200.Body)
		_ = resp200.Body.Close()
		etag := resp200.Header.Get("ETag")
		if resp200.StatusCode != http.StatusOK || !strings.HasPrefix(etag, `W/"`) {
			t.Fatalf("settled GET %s got code=%d etag=%q", path, resp200.StatusCode, etag)
		}
		etag200Count.Add(1)

		req304, _ := http.NewRequest(http.MethodGet, baseURL+path, nil)
		req304.Header.Set("X-Babel-Auth-Token", authToken)
		req304.Header.Set("If-None-Match", etag)
		resp304, err304 := httpClient.Do(req304)
		if err304 != nil {
			t.Fatalf("settled 304 GET %s failed: %v", path, err304)
		}
		b304, _ := io.ReadAll(resp304.Body)
		_ = resp304.Body.Close()
		if resp304.StatusCode != http.StatusNotModified || len(b304) != 0 {
			t.Fatalf("settled 304 GET %s got code=%d bodyLen=%d", path, resp304.StatusCode, len(b304))
		}
		etag304Count.Add(1)

		req401, _ := http.NewRequest(http.MethodGet, baseURL+path, nil)
		req401.Header.Set("If-None-Match", etag)
		resp401, err401 := httpClient.Do(req401)
		if err401 != nil {
			t.Fatalf("settled 401 GET %s failed: %v", path, err401)
		}
		_, _ = io.Copy(io.Discard, resp401.Body)
		_ = resp401.Body.Close()
		if resp401.StatusCode != http.StatusUnauthorized || resp401.Header.Get("ETag") != "" {
			t.Fatalf("settled 401 GET %s got code=%d etag=%q", path, resp401.StatusCode, resp401.Header.Get("ETag"))
		}
		auth401Count.Add(1)
	}

	if len(errList) > 0 {
		t.Fatalf("Wave 40 soak errors (%d+):\n%s", len(errList), strings.Join(errList, "\n"))
	}
	if proxyOK.Load() != totalRequests {
		t.Fatalf("expected all %d concurrent mixed requests to succeed, got %d", totalRequests, proxyOK.Load())
	}
	if distilledOK.Load() == 0 {
		t.Fatalf("expected coding-agent tool outputs + prose to adopt compression, got distilledOK=0")
	}
	if etag200Count.Load() == 0 || etag304Count.Load() == 0 || auth401Count.Load() == 0 {
		t.Fatalf("expected non-zero ETag 200/304/401 counts, got 200=%d 304=%d 401=%d",
			etag200Count.Load(), etag304Count.Load(), auth401Count.Load())
	}
	if reloadCount.Load() == 0 {
		t.Fatalf("expected at least 1 concurrent config hot-reload, got 0")
	}

	// Clean shutdown flush.
	shutdown()
	select {
	case serveErr := <-errCh:
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			t.Fatalf("unexpected Serve error on shutdown: %v", serveErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server Serve exit after shutdown")
	}

	httpClient.CloseIdleConnections()
	sharedProxyOutboundTransport.CloseIdleConnections()
	compilerA.CloseClientConnections()
	compilerB.CloseClientConnections()
	upstreamSrv.CloseClientConnections()

	// Verify persisted audit, savings, and config files flushed cleanly inside temp HOME.
	for label, p := range map[string]string{
		"config":          configPath(),
		"audit_history":   auditHistoryFilePath(),
		"savings_history": savingsFilePath(),
	} {
		if !strings.HasPrefix(filepath.Clean(p), filepath.Clean(homeDir)) {
			t.Fatalf("%s path %q not isolated under %q", label, p, homeDir)
		}
		raw, rErr := os.ReadFile(p)
		if rErr != nil || !json.Valid(raw) {
			t.Fatalf("persisted %s invalid or missing (%q): err=%v", label, p, rErr)
		}
	}

	// Bounded polling for GC + worker goroutine settle (no brittle fixed sleep).
	settleDeadline := time.Now().Add(4 * time.Second)
	var finalGoroutines int
	for {
		runtime.Gosched()
		runtime.GC()
		finalGoroutines = runtime.NumGoroutine()
		if finalGoroutines <= baselineGoroutines+2 || time.Now().After(settleDeadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	goroutineDelta := finalGoroutines - baselineGoroutines
	if finalGoroutines > baselineGoroutines+2 {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		t.Fatalf("goroutine leak detected after Wave 40 soak: baseline=%d final=%d delta=%+d\n%s",
			baselineGoroutines, finalGoroutines, goroutineDelta, string(buf[:n]))
	}

	runtime.GC()
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	heapDeltaBytes := int64(memAfter.HeapAlloc) - int64(memBefore.HeapAlloc)
	const maxHeapDeltaBytes = 64 * 1024 * 1024
	if heapDeltaBytes > maxHeapDeltaBytes {
		t.Fatalf("unbounded heap growth after Wave 40 soak: before=%d after=%d delta=%d bytes (> %d)",
			memBefore.HeapAlloc, memAfter.HeapAlloc, heapDeltaBytes, maxHeapDeltaBytes)
	}

	t.Logf("Wave 40 soak passed: reqs=%d adopted=%d reloads=%d etag200=%d etag304=%d auth401=%d goroutines=%d->%d (delta=%+d) heapAlloc=%d->%d (delta=%+d bytes)",
		proxyOK.Load(), distilledOK.Load(), reloadCount.Load(),
		etag200Count.Load(), etag304Count.Load(), auth401Count.Load(),
		baselineGoroutines, finalGoroutines, goroutineDelta,
		memBefore.HeapAlloc, memAfter.HeapAlloc, heapDeltaBytes)
}
