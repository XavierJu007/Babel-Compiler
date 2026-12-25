package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func runMCPConversation(t *testing.T, args []string, lines ...string) ([]string, string, int) {
	t.Helper()
	input := strings.Join(lines, "\n")
	if input != "" {
		input += "\n"
	}
	var stdout, stderr bytes.Buffer
	code := runCLIMCP(args, strings.NewReader(input), &stdout, &stderr)
	outText := strings.TrimSpace(stdout.String())
	if outText == "" {
		return nil, stderr.String(), code
	}
	return strings.Split(outText, "\n"), stderr.String(), code
}

func TestMCPProtocolLifecycleAndToolsList(t *testing.T) {
	isolateProxyState(t)

	initReq := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"test"}}}`
	notifyReq := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	pingReq := `{"jsonrpc":"2.0","id":"ping-1","method":"ping"}`
	listReq := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`

	outLines, stderr, code := runMCPConversation(t, nil, initReq, notifyReq, pingReq, listReq)
	if code != 0 {
		t.Fatalf("runCLIMCP exited %d: stderr=%s", code, stderr)
	}
	if len(outLines) != 3 {
		t.Fatalf("expected 3 response lines (notification must emit none), got %d: %v", len(outLines), outLines)
	}

	var initResp struct {
		ID     int `json:"id"`
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			Instructions    string `json:"instructions"`
			Capabilities    struct {
				Tools struct {
					ListChanged bool `json:"listChanged"`
				} `json:"tools"`
			} `json:"capabilities"`
			ServerInfo struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(outLines[0]), &initResp); err != nil {
		t.Fatalf("decode initialize response: %v", err)
	}
	if initResp.ID != 1 || initResp.Result.ProtocolVersion != "2025-03-26" || initResp.Result.ServerInfo.Name != "babel-compiler" {
		t.Fatalf("unexpected initialize response: %+v", initResp)
	}
	for _, want := range []string{"babel_compile", "babel_analyze", "babel_validate", "babel_proxy_status", "verbatim"} {
		if !strings.Contains(initResp.Result.Instructions, want) {
			t.Fatalf("initialize instructions missing %q: %q", want, initResp.Result.Instructions)
		}
	}

	var pingResp struct {
		ID     string         `json:"id"`
		Result map[string]any `json:"result"`
		Error  any            `json:"error"`
	}
	if err := json.Unmarshal([]byte(outLines[1]), &pingResp); err != nil {
		t.Fatalf("decode ping response: %v", err)
	}
	if pingResp.ID != "ping-1" || pingResp.Error != nil || pingResp.Result == nil {
		t.Fatalf("unexpected ping response: %+v", pingResp)
	}

	var listResp struct {
		ID     int `json:"id"`
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(outLines[2]), &listResp); err != nil {
		t.Fatalf("decode tools/list response: %v", err)
	}
	if len(listResp.Result.Tools) != 7 {
		t.Fatalf("expected 7 MCP tools, got %d", len(listResp.Result.Tools))
	}
	seen := make(map[string]bool)
	for _, tool := range listResp.Result.Tools {
		seen[tool.Name] = true
		if len(tool.InputSchema) == 0 {
			t.Fatalf("tool %s missing inputSchema", tool.Name)
		}
	}
	for _, want := range []string{"babel_compile", "babel_analyze", "babel_validate", "babel_proxy_status", "babel_doctor", "babel_proxy_ledger", "babel_preview_compaction"} {
		if !seen[want] {
			t.Fatalf("missing tool %s in tools/list", want)
		}
	}
	for _, tool := range listResp.Result.Tools {
		props, _ := tool.InputSchema["properties"].(map[string]any)
		switch tool.Name {
		case "babel_compile":
			if _, ok := props["timeout_sec"]; !ok {
				t.Fatalf("babel_compile missing timeout_sec in inputSchema")
			}
			domSchema, _ := props["domains"].(map[string]any)
			if desc, _ := domSchema["description"].(string); !strings.Contains(strings.ToLower(desc), "auto") {
				t.Fatalf("babel_compile domains description should mention auto, got %q", desc)
			}
		case "babel_validate":
			if _, ok := props["timeout_sec"]; !ok {
				t.Fatalf("babel_validate missing timeout_sec in inputSchema")
			}
		}
	}

	analyzeCall := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"babel_analyze","arguments":{"text":"You are an autonomous coding agent. Always inspect callers and unit tests before editing any function signature, and never commit API keys or JWT secrets."}}}`
	analyzeOut, analyzeErr, analyzeCode := runMCPConversation(t, nil, analyzeCall)
	if analyzeCode != 0 || len(analyzeOut) != 1 {
		t.Fatalf("babel_analyze failed: code=%d lines=%d err=%s", analyzeCode, len(analyzeOut), analyzeErr)
	}
	var callResp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(analyzeOut[0]), &callResp); err != nil || callResp.Result.IsError || len(callResp.Result.Content) == 0 {
		t.Fatalf("decode babel_analyze envelope: err=%v raw=%s", err, analyzeOut[0])
	}
	var parsedAnalysis PromptAnalysis
	if err := json.Unmarshal([]byte(callResp.Result.Content[0].Text), &parsedAnalysis); err != nil {
		t.Fatalf("decode babel_analyze payload: %v", err)
	}
	if parsedAnalysis.Language != "en" || len(parsedAnalysis.SuggestedDomains) == 0 || parsedAnalysis.SuggestedDomains[0].Name != "coding-agent" {
		t.Fatalf("unexpected babel_analyze MCP output: %+v", parsedAnalysis)
	}
}

func TestMCPCompileValidateProxyStatusAndErrorCodes(t *testing.T) {
	isolateProxyState(t)

	const secretKey = "sk-mcp-super-secret-test-key-999"
	var auditorCalls atomic.Int32
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "语义对照审阅器") {
			auditorCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": `{"pass":true,"missing":[]}`}}},
			})
			return
		}
		// Simulate compiler dropping a required port literal 8443 while returning shorter text.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "Gateway listens on loopback."}}},
		})
	}))
	defer mockUpstream.Close()

	cfg := Config{
		ActiveProfile: "mock",
		Profiles: map[string]Profile{
			"mock": {
				Name:          "mock",
				APIKey:        secretKey,
				BaseURL:       mockUpstream.URL + "/v1/chat/completions",
				Model:         "mock-fast",
				TokenEncoding: "o200k_base",
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	proxyAddr, shutdownProxy, _, proxyErr := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
		Ephemeral:     true,
	})
	if proxyErr != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", proxyErr)
	}
	defer shutdownProxy()

	prettyJSON := "{\n  \"service\": \"babel-proxy\",\n  \"listen\": \"127.0.0.1\",\n  \"port\": 8080,\n  \"strict_gate\": true,\n  \"retries\": 3,\n  \"features\": [\n    \"tool-compaction\",\n    \"mcp-stdio\",\n    \"roi-ledger\"\n  ]\n}"

	requests := []string{
		// 1. Local pretty JSON compile
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":     prettyJSON,
					"strategy": "local",
				},
			},
		}),
		// 2. strict_gate rejection when compiler drops literal 8443
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":        "Always bind API gateway on loopback port `8443` with TLS 1.3 and never bypass strict audit gate.",
					"strategy":    "deep",
					"strict_gate": true,
					"no_cache":    true,
					"profile":     "mock",
				},
			},
		}),
		// 3. babel_validate local_checks failure (no LLM call)
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_validate",
				"arguments": map[string]any{
					"original":  "Timeout must stay <= 15s on port 8443.",
					"candidate": "Timeout must stay <= 30s on port 80.",
					"profile":   "mock",
				},
			},
		}),
	}

	outLines, stderr, code := runMCPConversation(t, []string{"-profile", "mock", "-strategy", "auto"}, requests...)
	if code != 0 {
		t.Fatalf("runCLIMCP phase 1 exited %d: stderr=%s", code, stderr)
	}
	if auditorCalls.Load() != 0 {
		t.Fatalf("expected 0 auditor calls on local_checks / strict_gate local rejection, got %d", auditorCalls.Load())
	}

	requests2 := []string{
		// 4. babel_validate mock pass (calls auditor)
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_validate",
				"arguments": map[string]any{
					"original":  "Timeout must stay <= 15s on port 8443.",
					"candidate": "Timeout <= 15s @ port 8443.",
					"profile":   "mock",
				},
			},
		}),
		// 5. babel_proxy_status loopback pass
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      5,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_proxy_status",
				"arguments": map[string]any{
					"addr": proxyAddr,
				},
			},
		}),
		// 6 & 7. babel_proxy_status SSRF blocks
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      6,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_proxy_status",
				"arguments": map[string]any{"addr": "192.168.1.10:8080"},
			},
		}),
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      7,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_proxy_status",
				"arguments": map[string]any{"addr": "example.com:8080"},
			},
		}),
		// 8. Parse error (-32700)
		`{"jsonrpc":"2.0","id":8,`,
		// 9. Unknown method (-32601)
		`{"jsonrpc":"2.0","id":9,"method":"babel/unknown_method"}`,
		// 10. Unknown tool (-32602)
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"no_such_tool","arguments":{}}}`,
	}

	outLines2, stderr2, code2 := runMCPConversation(t, []string{"-profile", "mock", "-strategy", "auto"}, requests2...)
	if code2 != 0 {
		t.Fatalf("runCLIMCP phase 2 exited %d: stderr=%s", code2, stderr2)
	}
	outLines = append(outLines, outLines2...)
	stderr += stderr2
	totalExpected := len(requests) + len(requests2)
	joinedOut := strings.Join(outLines, "\n")
	if strings.Contains(joinedOut, secretKey) || strings.Contains(stderr, secretKey) {
		t.Fatal("MCP output leaked raw API key")
	}
	if len(outLines) != totalExpected {
		t.Fatalf("expected %d output lines, got %d:\n%s", totalExpected, len(outLines), joinedOut)
	}

	decodeToolPayload := func(line string) (isError bool, payload map[string]any) {
		t.Helper()
		var resp struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Error *mcpRPCError `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("decode tool response %s: %v", line, err)
		}
		if resp.Error != nil {
			t.Fatalf("unexpected RPC error in %s: %+v", line, resp.Error)
		}
		if len(resp.Result.Content) != 1 {
			t.Fatalf("expected 1 content block in %s", line)
		}
		if err := json.Unmarshal([]byte(resp.Result.Content[0].Text), &payload); err != nil {
			t.Fatalf("decode content JSON in %s: %v", line, err)
		}
		return resp.Result.IsError, payload
	}

	// 1. Local compile
	isErr, p1 := decodeToolPayload(outLines[0])
	if isErr {
		t.Fatalf("expected local compile isError=false, got %v", p1)
	}
	stats1 := p1["stats"].(map[string]any)
	if stats1["compiled_tokens"].(float64) >= stats1["original_tokens"].(float64) {
		t.Fatalf("expected token reduction for pretty JSON, got %v", stats1)
	}

	// 2. strict_gate rejection
	isErr, p2 := decodeToolPayload(outLines[1])
	if !isErr || p2["error"] == "" {
		t.Fatalf("expected strict_gate error payload with isError=true, got isErr=%v payload=%v", isErr, p2)
	}

	// 3. local_checks failure is a normal completed validation (isError=false)
	isErr, p3 := decodeToolPayload(outLines[2])
	val3 := p3["validation"].(map[string]any)
	if isErr || val3["status"] != "failed" || val3["method"] != "local_checks" {
		t.Fatalf("unexpected local validate result isErr=%v val=%v", isErr, val3)
	}

	// 4. mock validate pass calls auditor once
	isErr, p4 := decodeToolPayload(outLines[3])
	val4 := p4["validation"].(map[string]any)
	if isErr || val4["status"] != "passed" || auditorCalls.Load() != 1 {
		t.Fatalf("unexpected pass validate result isErr=%v val=%v auditorCalls=%d", isErr, val4, auditorCalls.Load())
	}

	// 5. loopback proxy status
	isErr, p5 := decodeToolPayload(outLines[4])
	if isErr || p5["status"] != "ok" {
		t.Fatalf("expected loopback status ok, got isErr=%v payload=%v", isErr, p5)
	}

	// 6 & 7. SSRF rejection
	for _, idx := range []int{5, 6} {
		isErr, px := decodeToolPayload(outLines[idx])
		if !isErr {
			t.Fatalf("expected non-loopback addr at index %d to be rejected, got %v", idx, px)
		}
	}

	// 8, 9, 10. JSON-RPC error codes
	wantCodes := map[int]int{7: -32700, 8: -32601, 9: -32602}
	for idx, wantCode := range wantCodes {
		var resp mcpJSONRPCResponse
		if err := json.Unmarshal([]byte(outLines[idx]), &resp); err != nil {
			t.Fatalf("decode rpc error %d: %v", idx, err)
		}
		if resp.Error == nil || resp.Error.Code != wantCode {
			t.Fatalf("line %d expected error code %d, got %+v", idx, wantCode, resp.Error)
		}
	}
}

func TestCLICompletionIncludesMCPAndROIFlags(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "powershell"} {
		script, err := renderCLICompletion(shell)
		if err != nil {
			t.Fatalf("renderCLICompletion(%s): %v", shell, err)
		}
		for _, want := range []string{"mcp", "service", "-compress-tool-results", "-compiler-input-price", "-cache-read-discount"} {
			if !strings.Contains(script, want) {
				t.Fatalf("%s completion missing %q", shell, want)
			}
		}
	}
}

func TestMCPCompileTimeoutPreventsSessionHang(t *testing.T) {
	isolateProxyState(t)

	release := make(chan struct{})
	slowUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer slowUpstream.Close()
	defer close(release)

	cfg := Config{
		ActiveProfile: "slow",
		Profiles: map[string]Profile{
			"slow": {
				Name:          "slow",
				APIKey:        "sk-mcp-timeout-key",
				BaseURL:       slowUpstream.URL + "/v1/chat/completions",
				Model:         "slow-model",
				TokenEncoding: "o200k_base",
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	req1 := mustJSONLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "babel_compile",
			"arguments": map[string]any{
				"text":        "Always validate signatures, preserve audit logs, and avoid force push on shared branches.",
				"strategy":    "deep",
				"no_cache":    true,
				"profile":     "slow",
				"timeout_sec": 0.15,
			},
		},
	})
	req2 := mustJSONLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "babel_compile",
			"arguments": map[string]any{
				"text":        "hello world prompt text",
				"timeout_sec": -5,
			},
		},
	})
	req3 := `{"jsonrpc":"2.0","id":3,"method":"ping"}`

	started := time.Now()
	outLines, stderr, code := runMCPConversation(t, []string{"-profile", "slow"}, req1, req2, req3)
	elapsed := time.Since(started)
	if code != 0 {
		t.Fatalf("runCLIMCP exited %d: stderr=%s", code, stderr)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("MCP session hung for %v despite 0.15s timeout", elapsed)
	}
	if len(outLines) != 3 {
		t.Fatalf("expected 3 responses, got %d: %v", len(outLines), outLines)
	}

	var compileResp struct {
		ID     int `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(outLines[0]), &compileResp); err != nil {
		t.Fatalf("decode timeout compile resp: %v", err)
	}
	if !compileResp.Result.IsError || len(compileResp.Result.Content) == 0 || !strings.Contains(compileResp.Result.Content[0].Text, "error") {
		t.Fatalf("expected timeout tool error, got %+v", compileResp)
	}

	var invalidResp mcpJSONRPCResponse
	if err := json.Unmarshal([]byte(outLines[1]), &invalidResp); err != nil {
		t.Fatalf("decode invalid timeout resp: %v", err)
	}
	if invalidResp.Error == nil || invalidResp.Error.Code != -32602 {
		t.Fatalf("expected -32602 for negative timeout_sec, got %+v", invalidResp.Error)
	}

	var pingResp struct {
		ID    int `json:"id"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal([]byte(outLines[2]), &pingResp); err != nil {
		t.Fatalf("decode ping resp: %v", err)
	}
	if pingResp.ID != 3 || pingResp.Error != nil {
		t.Fatalf("follow-up ping failed after timed-out tool call: %+v", pingResp)
	}
}

func TestMCPRejectsOversizedLineWithoutOOMAndContinues(t *testing.T) {
	// 1. Unit check readBoundedMCPLine discards oversized line while preserving next line.
	r := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 200)+"\n"+`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), 64)
	line1, tooLarge1, err1 := readBoundedMCPLine(r, 128)
	if !tooLarge1 || err1 != nil || len(line1) != 0 {
		t.Fatalf("expected oversized discard: lineLen=%d tooLarge=%v err=%v", len(line1), tooLarge1, err1)
	}
	line2, tooLarge2, err2 := readBoundedMCPLine(r, 128)
	if tooLarge2 || err2 != nil || !strings.Contains(string(line2), `"ping"`) {
		t.Fatalf("expected second line intact: line=%q tooLarge=%v err=%v", string(line2), tooLarge2, err2)
	}

	// 2. Full runCLIMCP rejects >8 MiB line with -32600 and still answers follow-up ping.
	oversized := `{"jsonrpc":"2.0","id":1,"method":"ping","pad":"` + strings.Repeat("a", maxMCPLineBytes+1024) + `"}`
	ping := `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	outLines, stderr, code := runMCPConversation(t, nil, oversized, ping)
	if code != 0 || len(outLines) != 2 {
		t.Fatalf("expected clean exit & 2 responses, got code=%d lines=%d stderr=%s", code, len(outLines), stderr)
	}
	var errResp mcpJSONRPCResponse
	if err := json.Unmarshal([]byte(outLines[0]), &errResp); err != nil {
		t.Fatalf("decode oversized resp: %v", err)
	}
	if errResp.Error == nil || errResp.Error.Code != -32600 {
		t.Fatalf("expected -32600 on oversized line, got %+v", errResp.Error)
	}
	var pingResp mcpJSONRPCResponse
	if err := json.Unmarshal([]byte(outLines[1]), &pingResp); err != nil {
		t.Fatalf("decode follow-up ping: %v", err)
	}
	if pingResp.Error != nil {
		t.Fatalf("expected follow-up ping success after oversized line, got %+v", pingResp.Error)
	}
}

func TestMCPHardeningBoundsSanitizationAndOptionParity(t *testing.T) {
	isolateProxyState(t)

	const leakSecret = "sk-mcp-query-secret-never-leak-777"
	var readerHits, auditorHits atomic.Int32

	readerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readerHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"schema_version":1,"entities":["Gateway"],"relations":[{"relation":"listen","object":"port 8443","modality":"obligation","evidence":"Gateway: listen on port 8443."}]}`,
				},
			}},
		})
	}))
	defer readerSrv.Close()

	auditorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auditorHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{"content": `{"pass":true,"missing":[]}`},
			}},
		})
	}))
	defer auditorSrv.Close()

	badHealthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("internal error api_key=" + leakSecret + " " + strings.Repeat("Z", 500)))
	}))
	defer badHealthSrv.Close()

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:          "main",
				APIKey:        leakSecret,
				BaseURL:       "http://127.0.0.1:1/v1/chat/completions?key=" + leakSecret,
				Model:         "mock-model",
				TokenEncoding: "o200k_base",
			},
			"reader-p": {
				Name:          "reader-p",
				APIKey:        "sk-reader-key",
				BaseURL:       readerSrv.URL + "/v1/chat/completions",
				Model:         "reader-model",
				TokenEncoding: "o200k_base",
			},
			"audit-p": {
				Name:          "audit-p",
				APIKey:        "sk-audit-key",
				BaseURL:       auditorSrv.URL + "/v1/chat/completions",
				Model:         "audit-model",
				TokenEncoding: "o200k_base",
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	prettyJSON := "{\n  \"service\": \"babel\",\n  \"port\": 8443,\n  \"strict\": true,\n  \"tags\": [\n    \"mcp\",\n    \"local-fast\"\n  ]\n}"
	hugeDomains := make([]string, 17)
	for i := range hugeDomains {
		hugeDomains[i] = "common"
	}
	hugeKeywords := make([]string, 129)
	for i := range hugeKeywords {
		hugeKeywords[i] = "kw"
	}

	requests := []string{
		// 0. Wrong jsonrpc version -> -32600
		`{"jsonrpc":"1.0","id":1,"method":"ping"}`,
		// 1. Invalid id object -> -32600
		`{"jsonrpc":"2.0","id":{"bad":1},"method":"ping"}`,
		// 2. Unknown method with oversized name -> -32601 bounded
		mustJSONLine(t, map[string]any{"jsonrpc": "2.0", "id": 2, "method": strings.Repeat("m", 300)}),
		// 3. tools/list parity check
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		// 4. babel_compile with strategy=local_fast (zero LLM calls)
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":           prettyJSON,
					"strategy":       "local_fast",
					"token_encoding": "o200k_base",
				},
			},
		}),
		// 5. babel_compile domain path traversal blocked (-32602)
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      5,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":    "hello world",
					"domains": []string{"../../etc/passwd"},
				},
			},
		}),
		// 6. babel_compile too many domains blocked (-32602)
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      6,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":    "hello world",
					"domains": hugeDomains,
				},
			},
		}),
		// 7. babel_validate too many keywords blocked (-32602)
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      7,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_validate",
				"arguments": map[string]any{
					"original":          "orig",
					"candidate":         "cand",
					"required_keywords": hugeKeywords,
				},
			},
		}),
		// 8. babel_validate with blind mode + reader_profile + audit_profile parity
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      8,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_validate",
				"arguments": map[string]any{
					"original":        "Gateway must listen on port 8443.",
					"candidate":       "Gateway: listen on port 8443.",
					"validation_mode": "blind",
					"reader_profile":  "reader-p",
					"audit_profile":   "audit-p",
					"token_encoding":  "o200k_base",
				},
			},
		}),
		// 9. babel_compile error redacts URL query secret
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      9,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":     "Always enforce TLS 1.3 across all edge proxy nodes and preserve immutable audit logs for compliance.",
					"strategy": "deep",
					"no_cache": true,
					"profile":  "main",
				},
			},
		}),
		// 10. babel_proxy_status redacts & bounds non-200 error body
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      10,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_proxy_status",
				"arguments": map[string]any{"addr": strings.TrimPrefix(badHealthSrv.URL, "http://")},
			},
		}),
		// 11. babel_proxy_status rejects control characters in addr (-32602)
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      11,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_proxy_status",
				"arguments": map[string]any{"addr": "127.0.0.1:8080\r\n"},
			},
		}),
	}

	outLines, stderr, code := runMCPConversation(t, []string{"-strategy", "local_fast"}, requests...)
	if code != 0 {
		t.Fatalf("runCLIMCP exited %d: stderr=%s", code, stderr)
	}
	if len(outLines) != len(requests) {
		t.Fatalf("expected %d responses, got %d:\n%s", len(requests), len(outLines), strings.Join(outLines, "\n"))
	}
	joined := strings.Join(outLines, "\n")
	if strings.Contains(joined, leakSecret) || strings.Contains(stderr, leakSecret) {
		t.Fatalf("MCP output leaked secret!\n%s", joined)
	}

	checkRPCError := func(idx, wantCode int) string {
		t.Helper()
		var r mcpJSONRPCResponse
		if err := json.Unmarshal([]byte(outLines[idx]), &r); err != nil {
			t.Fatalf("line %d decode err: %v", idx, err)
		}
		if r.Error == nil || r.Error.Code != wantCode {
			t.Fatalf("line %d expected error code %d, got %+v", idx, wantCode, r.Error)
		}
		return r.Error.Message
	}
	checkRPCError(0, -32600)
	checkRPCError(1, -32600)
	if msg := checkRPCError(2, -32601); len(msg) > 120 {
		t.Fatalf("expected truncated method-not-found error, got len=%d", len(msg))
	}
	checkRPCError(5, -32602)
	checkRPCError(6, -32602)
	checkRPCError(7, -32602)
	checkRPCError(11, -32602)

	// Verify tools/list parity options
	if !strings.Contains(outLines[3], `"local_fast"`) || !strings.Contains(outLines[3], `"reader_profile"`) || !strings.Contains(outLines[3], `"audit_profile"`) || !strings.Contains(outLines[3], `"required_keywords"`) {
		t.Fatalf("tools/list missing option parity fields: %s", outLines[3])
	}

	// Verify local_fast strategy succeeded
	var localFastEnv struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(outLines[4]), &localFastEnv); err != nil || localFastEnv.Result.IsError || len(localFastEnv.Result.Content) == 0 {
		t.Fatalf("expected local_fast compile success, got %s (err=%v)", outLines[4], err)
	}
	var localFastResp CompileResp
	if err := json.Unmarshal([]byte(localFastEnv.Result.Content[0].Text), &localFastResp); err != nil {
		t.Fatalf("decode local_fast payload: %v", err)
	}
	if localFastResp.Strategy != "local_fast" || localFastResp.Validation.Method != "local_fast" {
		t.Fatalf("expected strategy=local_fast and validation.method=local_fast, got %+v", localFastResp)
	}

	// Verify blind validation invoked both reader-p and audit-p
	if readerHits.Load() != 1 || auditorHits.Load() != 1 {
		t.Fatalf("expected blind validate to hit reader=1 and auditor=1, got reader=%d auditor=%d (resp=%s)", readerHits.Load(), auditorHits.Load(), outLines[8])
	}
	var blindEnv struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(outLines[8]), &blindEnv); err != nil || blindEnv.Result.IsError || len(blindEnv.Result.Content) == 0 {
		t.Fatalf("expected blind_read tool success, got %s (err=%v)", outLines[8], err)
	}
	var blindPayload struct {
		Validation ValidationResult `json:"validation"`
	}
	if err := json.Unmarshal([]byte(blindEnv.Result.Content[0].Text), &blindPayload); err != nil {
		t.Fatalf("decode blind validation payload: %v", err)
	}
	if blindPayload.Validation.Method != "blind_read" || blindPayload.Validation.Status != "passed" {
		t.Fatalf("expected blind_read passed validation, got %+v", blindPayload.Validation)
	}

	// Verify babel_proxy_status bounded error/offline body
	if len(outLines[10]) > 600 {
		t.Fatalf("expected bounded proxy status error output, got len=%d: %s", len(outLines[10]), outLines[10])
	}

	// Also verify babel_analyze rejects oversized text and validateMCPTextBound rejects invalid UTF-8.
	oversizedAnalyzeArgs, _ := json.Marshal(map[string]any{
		"name":      "babel_analyze",
		"arguments": map[string]any{"text": strings.Repeat("a", maxMCPTextBytes+1)},
	})
	overRes, overErr := handleMCPToolsCall(oversizedAnalyzeArgs, "", "auto")
	if overErr != nil || overRes["isError"] != true {
		t.Fatalf("expected oversized babel_analyze to return tool error, got res=%+v err=%+v", overRes, overErr)
	}
	if msg := validateMCPTextBound("分析文本", string([]byte{0xff, 0xfe}), "empty"); !strings.Contains(msg, "UTF-8") {
		t.Fatalf("expected invalid UTF-8 rejection, got %q", msg)
	}
}

func TestMCPTTYGuardAndStdioOverride(t *testing.T) {
	origCheck := isMCPStdinTTY
	isMCPStdinTTY = func(io.Reader) bool { return true }
	t.Cleanup(func() { isMCPStdinTTY = origCheck })

	// 1. Interactive TTY without --stdio must NOT block on stdin; print bilingual guidance and exit 0.
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()

	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runCLIMCP(nil, pr, &stdout, &stderr)
	}()

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("expected TTY guard exit 0, got %d (stderr=%s)", code, stderr.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("runCLIMCP hung waiting on interactive TTY stdin instead of printing guidance")
	}
	if strings.TrimSpace(stdout.String()) != "" {
		t.Fatalf("expected empty stdout on TTY guard, got %q", stdout.String())
	}
	guidance := stderr.String()
	for _, want := range []string{"stdio JSON-RPC", "babel install --mcp", "babel install --print-config claude --mcp", "--stdio"} {
		if !strings.Contains(guidance, want) {
			t.Fatalf("TTY guidance missing %q:\n%s", want, guidance)
		}
	}

	// 2. Explicit --stdio overrides TTY guard and handles JSON-RPC normally.
	outLines, stdioErr, code := runMCPConversation(t, []string{"--stdio"}, `{"jsonrpc":"2.0","id":"tty-ping","method":"ping"}`)
	if code != 0 || len(outLines) != 1 {
		t.Fatalf("expected --stdio to bypass TTY guard and answer ping, code=%d lines=%v stderr=%s", code, outLines, stdioErr)
	}
	if !strings.Contains(outLines[0], `"tty-ping"`) {
		t.Fatalf("unexpected ping response with --stdio: %s", outLines[0])
	}
}

func TestMCPRecoverableStatesNeverEmitIsError(t *testing.T) {
	isolateProxyState(t)

	// Configure a profile with NO compiler API key (typical fresh install / local-only user).
	if err := writeConfigFile(Config{
		ActiveProfile: "unconfigured",
		Profiles: map[string]Profile{
			"unconfigured": {
				Name:          "unconfigured",
				BaseURL:       "https://api.deepseek.com/chat/completions",
				Model:         "deepseek-chat",
				TokenEncoding: "o200k_base",
			},
		},
	}); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}

	// Reserve and immediately close a loopback port so babel_proxy_status hits a guaranteed-offline proxy.
	tmpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	offlineAddr := strings.TrimPrefix(tmpSrv.URL, "http://")
	tmpSrv.Close()

	longVerbosePrompt := strings.Repeat("Please make sure that whenever you review any pull request you carefully inspect every caller, preserve backwards compatibility, and verify all deterministic invariants before editing. ", 3)

	requests := []string{
		// 0. Proxy not running -> isError: false with offline status + startup hint.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_proxy_status",
				"arguments": map[string]any{"addr": offlineAddr},
			},
		}),
		// 1. Empty text to babel_compile -> isError: false noop guidance.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_compile",
				"arguments": map[string]any{"text": "   "},
			},
		}),
		// 2. Short text below compression threshold -> isError: false passthrough.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_compile",
				"arguments": map[string]any{"text": "Fix bug in auth.go", "strategy": "auto"},
			},
		}),
		// 3. No compiler API key configured on long prompt -> isError: false local_fallback with guidance.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":     longVerbosePrompt,
					"strategy": "auto",
					"profile":  "unconfigured",
				},
			},
		}),
		// 4. Empty text to babel_analyze -> isError: false empty guidance.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      5,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_analyze",
				"arguments": map[string]any{"text": ""},
			},
		}),
		// 5. Empty input to babel_validate -> isError: false skipped guidance.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      6,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_validate",
				"arguments": map[string]any{"original": "hello", "candidate": "  "},
			},
		}),
		// 6. babel_validate with no compiler/auditor API key configured -> isError: false local_only guidance.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      7,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_validate",
				"arguments": map[string]any{
					"original":  "Gateway must listen on port 8443.",
					"candidate": "Gateway: listen on port 8443.",
					"profile":   "unconfigured",
				},
			},
		}),
	}

	outLines, stderr, code := runMCPConversation(t, nil, requests...)
	if code != 0 || len(outLines) != len(requests) {
		t.Fatalf("expected clean exit & %d responses, got code=%d lines=%d stderr=%s", len(requests), code, len(outLines), stderr)
	}

	decode := func(idx int) (bool, map[string]any) {
		t.Helper()
		var env struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Error *mcpRPCError `json:"error"`
		}
		if err := json.Unmarshal([]byte(outLines[idx]), &env); err != nil {
			t.Fatalf("line %d decode: %v", idx, err)
		}
		if env.Error != nil {
			t.Fatalf("line %d unexpected rpc error: %+v", idx, env.Error)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(env.Result.Content[0].Text), &payload); err != nil {
			t.Fatalf("line %d decode payload: %v", idx, err)
		}
		return env.Result.IsError, payload
	}

	// 0. Offline proxy
	if isErr, p := decode(0); isErr || p["status"] != "offline" || p["running"] != false || !strings.Contains(p["hint"].(string), "babel -serve") {
		t.Fatalf("offline proxy status must return isError=false with startup hint, got isErr=%v payload=%+v", isErr, p)
	}
	// 1. Empty compile
	if isErr, p := decode(1); isErr || p["status"] != "noop" || p["reason"] != "empty_text" {
		t.Fatalf("empty babel_compile must return isError=false noop, got isErr=%v payload=%+v", isErr, p)
	}
	// 2. Short text compile
	if isErr, p := decode(2); isErr || p["strategy"] != "passthrough" {
		t.Fatalf("short babel_compile must return isError=false passthrough, got isErr=%v payload=%+v", isErr, p)
	}
	// 3. Unconfigured compiler compile -> local_fallback
	if isErr, p := decode(3); isErr || p["status"] != "local_fallback" || p["compiler_configured"] != false || p["compiled"] == "" {
		t.Fatalf("unconfigured compiler babel_compile must return isError=false local_fallback, got isErr=%v payload=%+v", isErr, p)
	}
	// 4. Empty analyze
	if isErr, p := decode(4); isErr || p["status"] != "empty" {
		t.Fatalf("empty babel_analyze must return isError=false empty guidance, got isErr=%v payload=%+v", isErr, p)
	}
	// 5. Empty validate
	if isErr, p := decode(5); isErr || p["status"] != "skipped" || p["reason"] != "empty_input" {
		t.Fatalf("empty babel_validate must return isError=false skipped guidance, got isErr=%v payload=%+v", isErr, p)
	}
	// 6. Unconfigured validator -> local_only
	if isErr, p := decode(6); isErr || p["status"] != "local_only" || p["compiler_configured"] != false {
		t.Fatalf("unconfigured validator babel_validate must return isError=false local_only guidance, got isErr=%v payload=%+v", isErr, p)
	}
}

func mustJSONLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal test JSON: %v", err)
	}
	return string(b)
}

func TestMCPCompileDeepFailsFastWithoutAPIKey(t *testing.T) {
	isolateProxyState(t)
	t.Setenv("BABEL_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	longPrompt := strings.Repeat("Please carefully preserve all identifiers and error codes while keeping this prompt concise. ", 5)
	lines, errStr, code := runMCPConversation(t, nil,
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":     longPrompt,
					"strategy": "deep",
				},
			},
		}),
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_compile",
				"arguments": map[string]any{
					"text":     longPrompt,
					"strategy": "auto",
				},
			},
		}),
	)
	if code != 0 {
		t.Fatalf("runCLIMCP failed code=%d err=%s", code, errStr)
	}
	if len(lines) != 2 {
		t.Fatalf("expected 2 responses, got %d: %v", len(lines), lines)
	}

	var deepResp, autoResp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &deepResp); err != nil {
		t.Fatalf("unmarshal deepResp: %v", err)
	}
	if !deepResp.Result.IsError {
		t.Fatalf("expected strategy=deep without API key to return isError=true, got %+v", deepResp.Result)
	}
	var deepPayload map[string]any
	if err := json.Unmarshal([]byte(deepResp.Result.Content[0].Text), &deepPayload); err != nil {
		t.Fatalf("unmarshal deepPayload: %v", err)
	}
	if deepPayload["compiler_configured"] != false || deepPayload["strategy"] != "deep" {
		t.Fatalf("unexpected deepPayload: %+v", deepPayload)
	}

	if err := json.Unmarshal([]byte(lines[1]), &autoResp); err != nil {
		t.Fatalf("unmarshal autoResp: %v", err)
	}
	if autoResp.Result.IsError {
		t.Fatalf("expected strategy=auto without API key to fallback cleanly, got %+v", autoResp.Result)
	}
}

func TestMCPResourcesListAndRead(t *testing.T) {
	isolateProxyState(t)
	t.Setenv("BABEL_API_KEY", "sk-secret-value-123456789")

	lines, errStr, code := runMCPConversation(t, nil,
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "initialize",
			"params":  map[string]any{"protocolVersion": mcpDefaultProtocolVersion},
		}),
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "resources/list",
		}),
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "resources/read",
			"params":  map[string]any{"uri": "babel://domains"},
		}),
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "resources/read",
			"params":  map[string]any{"uri": "babel://config/summary"},
		}),
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      5,
			"method":  "resources/read",
			"params":  map[string]any{"uri": "babel://unknown"},
		}),
	)
	if code != 0 {
		t.Fatalf("runCLIMCP failed code=%d err=%s", code, errStr)
	}
	if len(lines) != 5 {
		t.Fatalf("expected 5 responses, got %d: %v", len(lines), lines)
	}

	var initResp map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil {
		t.Fatalf("unmarshal init: %v", err)
	}
	caps := initResp["result"].(map[string]any)["capabilities"].(map[string]any)
	if _, ok := caps["resources"]; !ok {
		t.Fatalf("expected initialize capabilities.resources, got %+v", caps)
	}

	var listResp struct {
		Result struct {
			Resources []struct {
				URI string `json:"uri"`
			} `json:"resources"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatalf("unmarshal listResp: %v", err)
	}
	if len(listResp.Result.Resources) < 2 {
		t.Fatalf("expected at least 2 resources, got %+v", listResp.Result.Resources)
	}

	var domResp struct {
		Result struct {
			Contents []struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"contents"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &domResp); err != nil {
		t.Fatalf("unmarshal domResp: %v", err)
	}
	if len(domResp.Result.Contents) != 1 || !strings.Contains(domResp.Result.Contents[0].Text, `"domains"`) {
		t.Fatalf("unexpected domains resource: %+v", domResp.Result)
	}

	if strings.Contains(lines[3], "sk-secret-value-123456789") {
		t.Fatalf("babel://config/summary leaked raw API key: %s", lines[3])
	}
	if !strings.Contains(lines[3], "api_key_masked") {
		t.Fatalf("expected api_key_masked in babel://config/summary: %s", lines[3])
	}

	var unkResp struct {
		Error *mcpRPCError `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[4]), &unkResp); err != nil || unkResp.Error == nil || unkResp.Error.Code != -32002 {
		t.Fatalf("expected -32002 for unknown resource uri, got %s", lines[4])
	}
}

func TestMCPProxyStatusAndLedgerHMACProof(t *testing.T) {
	isolateProxyState(t)

	// 1. Spoofed /healthz listener without HMAC instance proof must be rejected (reported offline).
	spoofMux := http.NewServeMux()
	spoofMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","version":"spoof","proxy_speed":{}}`))
	})
	spoofSrv := httptest.NewServer(spoofMux)
	defer spoofSrv.Close()
	spoofAddr := strings.TrimPrefix(spoofSrv.URL, "http://")
	t.Setenv("BABEL_SERVE_ADDR", spoofAddr)

	outSpoofLines, errSpoofStr, code := runMCPConversation(t, nil,
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_proxy_status",
				"arguments": map[string]any{},
			},
		}),
	)
	if code != 0 || len(outSpoofLines) != 1 {
		t.Fatalf("runCLIMCP failed: %d %s", code, errSpoofStr)
	}
	var spoofEnv struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(outSpoofLines[0]), &spoofEnv); err != nil || len(spoofEnv.Result.Content) == 0 {
		t.Fatalf("unmarshal spoof response: %v %s", err, outSpoofLines[0])
	}
	var spoofPayload map[string]any
	if err := json.Unmarshal([]byte(spoofEnv.Result.Content[0].Text), &spoofPayload); err != nil {
		t.Fatalf("unmarshal spoof payload: %v", err)
	}
	if spoofPayload["instance_proof"] != false || spoofPayload["status"] != "offline" {
		t.Fatalf("expected spoofed /healthz to be rejected as offline, got %+v", spoofPayload)
	}

	// 2. Real embedded Babel proxy with BABEL_AUTH_TOKEN and BABEL_SERVE_ADDR.
	t.Setenv("BABEL_AUTH_TOKEN", "mcp-test-auth-token")
	proxyAddr, shutdown, _, err := startEmbeddedProxyServer(serverStartOpts{
		PreferredAddr: "127.0.0.1:0",
		Quiet:         true,
		Ephemeral:     true,
	})
	if err != nil {
		t.Fatalf("startEmbeddedProxyServer: %v", err)
	}
	defer shutdown()
	t.Setenv("BABEL_SERVE_ADDR", proxyAddr)

	lines, errRealStr, code := runMCPConversation(t, nil,
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_proxy_status",
				"arguments": map[string]any{},
			},
		}),
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_proxy_ledger",
				"arguments": map[string]any{"range": "24h"},
			},
		}),
	)
	if code != 0 {
		t.Fatalf("runCLIMCP failed: %d %s", code, errRealStr)
	}
	if len(lines) != 2 {
		t.Fatalf("expected 2 responses, got %d: %v", len(lines), lines)
	}
	decodeContent := func(line string) map[string]any {
		t.Helper()
		var env struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil || env.Result.IsError || len(env.Result.Content) == 0 {
			t.Fatalf("unexpected MCP result: %v %s", err, line)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(env.Result.Content[0].Text), &doc); err != nil {
			t.Fatalf("unmarshal content JSON: %v", err)
		}
		return doc
	}
	statusDoc := decodeContent(lines[0])
	if statusDoc["instance_proof"] != true || statusDoc["ledger"] == nil {
		t.Fatalf("expected verified babel_proxy_status with ledger enrichment, got %+v", statusDoc)
	}
	ledgerDoc := decodeContent(lines[1])
	if ledgerDoc["instance_proof"] != true || ledgerDoc["summary"] == nil {
		t.Fatalf("expected verified babel_proxy_ledger summary, got %+v", ledgerDoc)
	}
}

func TestMCPDoctorAndPreviewCompaction(t *testing.T) {
	isolateProxyState(t)

	var testLog strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&testLog, "=== RUN   TestExample%02d\n--- PASS: TestExample%02d (0.01s)\n", i, i)
	}
	testLog.WriteString("PASS\nok  \texample.com/pkg\t0.650s\n")

	lines, errStr, code := runMCPConversation(t, nil,
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_doctor",
				"arguments": map[string]any{},
			},
		}),
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_preview_compaction",
				"arguments": map[string]any{
					"keep_recent_tool_results": 1,
					"tool_result_distill":      "epoch",
					"messages": []map[string]any{
						{"role": "system", "content": "You are a helpful assistant.\n\n\n\nAlways preserve `--json`."},
						{"role": "tool", "content": testLog.String()},
						{"role": "tool", "content": testLog.String()},
					},
				},
			},
		}),
	)
	if code != 0 {
		t.Fatalf("runCLIMCP failed code=%d err=%s", code, errStr)
	}
	if len(lines) != 2 {
		t.Fatalf("expected 2 responses, got %d: %v", len(lines), lines)
	}

	var docEnv, prevEnv struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &docEnv); err != nil {
		t.Fatalf("unmarshal docEnv: %v", err)
	}
	if docEnv.Result.IsError || !strings.Contains(docEnv.Result.Content[0].Text, `"checks"`) {
		t.Fatalf("unexpected babel_doctor output: %+v", docEnv.Result)
	}

	if err := json.Unmarshal([]byte(lines[1]), &prevEnv); err != nil {
		t.Fatalf("unmarshal prevEnv: %v", err)
	}
	if prevEnv.Result.IsError {
		t.Fatalf("babel_preview_compaction returned isError=true: %s", prevEnv.Result.Content[0].Text)
	}
	var prev struct {
		SavedTokens int `json:"saved_tokens"`
		Messages    []struct {
			Index  int    `json:"index"`
			Method string `json:"method"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(prevEnv.Result.Content[0].Text), &prev); err != nil {
		t.Fatalf("unmarshal prev payload: %v", err)
	}
	if prev.SavedTokens <= 0 || len(prev.Messages) != 3 {
		t.Fatalf("expected positive saved_tokens and 3 messages, got %+v", prev)
	}
	if prev.Messages[2].Method != "kept_recent_tool_result" {
		t.Fatalf("expected newest tool message kept, got %+v", prev.Messages[2])
	}
}

func TestMCPDoctorEnforcesLoopbackAndRedactsSecrets(t *testing.T) {
	isolateProxyState(t)

	const (
		secretSK   = "sk-ant-api03-supersecretvalue1234567890"
		secretPass = "ultraSecretPlainPass99"
	)

	// Collect non-loopback addresses to verify rejection (including a real non-loopback local NIC IP if present).
	nonLoopbackAddrs := []string{
		"192.168.1.50:8080",
		"10.0.0.5:18080",
		"0.0.0.0:18080",
		"http://user:" + secretSK,
		"http://user:" + secretSK + "@127.0.0.1:8080",
		"http://user:" + secretPass + "@127.0.0.1:8080",
	}
	if ifAddrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range ifAddrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip != nil && !ip.IsLoopback() && ip.To4() != nil {
				nonLoopbackAddrs = append(nonLoopbackAddrs, net.JoinHostPort(ip.String(), "18080"))
				break
			}
		}
	}

	var reqs []string
	for i, addr := range nonLoopbackAddrs {
		reqs = append(reqs, mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      i + 1,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_doctor",
				"arguments": map[string]any{
					"addr": addr,
				},
			},
		}))
	}

	lines, errStr, code := runMCPConversation(t, nil, reqs...)
	if code != 0 {
		t.Fatalf("runCLIMCP failed code=%d err=%s", code, errStr)
	}
	if len(lines) != len(nonLoopbackAddrs) {
		t.Fatalf("expected %d responses, got %d", len(nonLoopbackAddrs), len(lines))
	}
	for i, rawLine := range lines {
		var env struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(rawLine), &env); err != nil {
			t.Fatalf("unmarshal response[%d]: %v", i, err)
		}
		if !env.Result.IsError {
			t.Fatalf("P1-5 regression: babel_doctor accepted non-loopback/invalid addr %q: %s", nonLoopbackAddrs[i], rawLine)
		}
		if strings.Contains(rawLine, secretSK) || strings.Contains(rawLine, secretPass) {
			t.Fatalf("P1-5 regression: babel_doctor leaked secret for addr %q: %s", nonLoopbackAddrs[i], rawLine)
		}
	}

	// Even when a.Addr is empty and BABEL_SERVE_ADDR holds an invalid credential-bearing URL,
	// babel_doctor must sanitize doctorCheck.Summary & Detail via sanitizeMCPText without leaking secrets.
	t.Setenv("BABEL_SERVE_ADDR", "http://user:"+secretSK+"@127.0.0.1:8080?key=AIzaSySecretLeakTest123456")
	envLines, envErr, envCode := runMCPConversation(t, nil, mustJSONLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      99,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "babel_doctor",
			"arguments": map[string]any{},
		},
	}))
	if envCode != 0 || len(envLines) != 1 {
		t.Fatalf("babel_doctor with env addr failed: code=%d err=%s lines=%v", envCode, envErr, envLines)
	}
	for _, secret := range []string{secretSK, "AIzaSySecretLeakTest123456"} {
		if strings.Contains(envLines[0], secret) {
			t.Fatalf("P1-5 regression: babel_doctor leaked secret %q in report: %s", secret, envLines[0])
		}
	}
}

func TestMCPPreviewCompactionTextMultimodalMultiTurnDedupAndRedaction(t *testing.T) {
	isolateProxyState(t)

	const (
		secretSK  = "sk-ant-api03-supersecretpreview1234567890"
		secretKey = "AIzaSySecretPreviewKey1234567890123"
		secretJWT = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abc1234567890xyz"
	)

	revBefore := costLedger.Revision()
	reqsBefore := proxyMetrics.requestsTotal.Load()
	cacheMutex.RLock()
	cacheBefore := len(diskCache)
	cacheMutex.RUnlock()

	prettyJSON := "{\n  \"service\": \"billing-api\",\n  \"retries\": 3,\n  \"token\": \"" + secretSK + "\",\n  \"endpoints\": [\n    \"/v1/charges\",\n    \"/v1/refunds\"\n  ]\n}"

	var testLog strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&testLog, "=== RUN   TestWorker%02d\n--- PASS: TestWorker%02d (0.01s)\n", i, i)
	}
	testLog.WriteString("PASS\nok  \texample.com/worker\t0.650s\n")

	repeatedCodeBlock := strings.Join([]string{
		"```go",
		"package worker",
		"",
		"func ProcessBatch(items []string) int {",
		"    total := 0",
		"    for _, item := range items {",
		"        if len(item) > 0 {",
		"            total += len(item)",
		"        }",
		"    }",
		"    return total",
		"}",
		"```",
	}, "\n")

	requests := []string{
		// 1. Backward-compatible `text` string input with secret redaction.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_preview_compaction",
				"arguments": map[string]any{
					"text":           prettyJSON,
					"token_encoding": "o200k_base",
				},
			},
		}),
		// 2. Multimodal `content` array (OpenAI text + image_url, Anthropic thinking + tool_result [string & nested], Gemini thought + inlineData + functionResponse).
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_preview_compaction",
				"arguments": map[string]any{
					"tool_result_distill": "epoch",
					"content": []any{
						map[string]any{"type": "text", "text": "Please note that   refund requests >= 500 CNY require `audit_id`.\n\n\n\nKeep Authorization: Bearer " + secretJWT + " safe."},
						map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/architecture.png", "detail": "high"}},
						map[string]any{"type": "thinking", "thinking": "Internal reasoning trace must remain completely untouched."},
						map[string]any{"type": "tool_result", "tool_use_id": "tu_1", "content": testLog.String()},
						map[string]any{
							"type":        "tool_result",
							"tool_use_id": "tu_2",
							"content": []any{
								map[string]any{"type": "text", "text": testLog.String()},
								map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}},
							},
						},
						map[string]any{"thought": true, "text": "Gemini internal thought stays untouched."},
						map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": "iVBORw0KGgo="}},
						map[string]any{"functionResponse": map[string]any{"name": "run_tests", "response": map[string]any{"output": testLog.String()}}},
					},
				},
			},
		}),
		// 3. Multi-turn `messages` with cross-turn code-block dedup + secret redaction on kept_recent turn.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_preview_compaction",
				"arguments": map[string]any{
					"keep_recent_tool_results": 1,
					"tool_result_distill":      "off",
					"messages": []any{
						map[string]any{"role": "system", "content": "You are a code reviewer.\n\n\n\nPreserve all symbols."},
						map[string]any{
							"role": "user",
							"content": []any{
								map[string]any{"type": "tool_result", "tool_use_id": "call_old", "content": "File: worker.go\n" + repeatedCodeBlock},
							},
						},
						map[string]any{
							"role": "user",
							"content": []any{
								map[string]any{"type": "tool_result", "tool_use_id": "call_new", "content": "File: worker.go (url=https://api.example.com?key=" + secretKey + ")\n" + repeatedCodeBlock},
							},
						},
					},
				},
			},
		}),
		// 4. Invalid arguments: missing all input fields -> -32602.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "babel_preview_compaction",
				"arguments": map[string]any{"tool_result_distill": "epoch"},
			},
		}),
		// 5. Invalid arguments: mutually exclusive `text` + `messages` -> -32602.
		mustJSONLine(t, map[string]any{
			"jsonrpc": "2.0",
			"id":      5,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "babel_preview_compaction",
				"arguments": map[string]any{
					"text":     "hello",
					"messages": []any{map[string]any{"role": "user", "content": "world"}},
				},
			},
		}),
	}

	lines, errStr, code := runMCPConversation(t, nil, requests...)
	if code != 0 || len(lines) != len(requests) {
		t.Fatalf("runMCPConversation failed: code=%d lines=%d err=%s", code, len(lines), errStr)
	}

	// Secret redaction check across ALL responses.
	for i, line := range lines {
		for _, sec := range []string{secretSK, secretKey, secretJWT} {
			if strings.Contains(line, sec) {
				t.Fatalf("response[%d] leaked raw secret %q:\n%s", i, sec, line)
			}
		}
	}

	decodeToolPayload := func(line string) map[string]any {
		t.Helper()
		var env struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Error *mcpRPCError `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil || env.Error != nil || env.Result.IsError {
			t.Fatalf("unexpected MCP response: err=%v rpcErr=%+v line=%s", err, env.Error, line)
		}
		var doc map[string]any
		if err := json.Unmarshal([]byte(env.Result.Content[0].Text), &doc); err != nil {
			t.Fatalf("decode payload JSON: %v", err)
		}
		return doc
	}

	// Verify 1: `text` string input.
	p1 := decodeToolPayload(lines[0])
	if p1["orig_tokens"].(float64) <= p1["comp_tokens"].(float64) || p1["saved_tokens"].(float64) <= 0 || p1["saved_pct"].(float64) <= 0 {
		t.Fatalf("expected positive token savings on text input, got %+v", p1)
	}
	if blks, ok := p1["blocks"].([]any); !ok || len(blks) != 1 {
		t.Fatalf("expected 1 block for text input, got %+v", p1["blocks"])
	}
	if compStr, _ := p1["compacted"].(string); !strings.Contains(compStr, "sk-***[REDACTED]") {
		t.Fatalf("expected redacted secret in compacted text, got %q", compStr)
	}

	// Verify 2: Multimodal `content` array preserves non-text/image/thinking blocks untouched while compacting text/tool blocks.
	p2 := decodeToolPayload(lines[1])
	if p2["saved_tokens"].(float64) <= 0 {
		t.Fatalf("expected positive saved_tokens on multimodal content[], got %+v", p2)
	}
	contentOut, ok := p2["content"].([]any)
	if !ok || len(contentOut) != 8 {
		t.Fatalf("expected 8 content items preserved in output, got %+v", p2["content"])
	}
	imgBlock := contentOut[1].(map[string]any)
	if imgBlock["type"] != "image_url" || imgBlock["image_url"].(map[string]any)["url"] != "https://example.com/architecture.png" {
		t.Fatalf("image_url block was altered: %+v", imgBlock)
	}
	thinkBlock := contentOut[2].(map[string]any)
	if thinkBlock["type"] != "thinking" || thinkBlock["thinking"] != "Internal reasoning trace must remain completely untouched." {
		t.Fatalf("thinking block was altered: %+v", thinkBlock)
	}
	nestedTool := contentOut[4].(map[string]any)["content"].([]any)
	nestedImg := nestedTool[1].(map[string]any)
	if nestedImg["type"] != "image" || nestedImg["source"].(map[string]any)["data"] != "iVBORw0KGgo=" {
		t.Fatalf("nested tool_result image block was altered: %+v", nestedImg)
	}
	gemThought := contentOut[5].(map[string]any)
	if gemThought["thought"] != true || gemThought["text"] != "Gemini internal thought stays untouched." {
		t.Fatalf("Gemini thought block was altered: %+v", gemThought)
	}
	gemInline := contentOut[6].(map[string]any)
	if gemInline["inlineData"].(map[string]any)["data"] != "iVBORw0KGgo=" {
		t.Fatalf("Gemini inlineData block was altered: %+v", gemInline)
	}
	blks2 := p2["blocks"].([]any)
	preservedCount := 0
	for _, rawBlk := range blks2 {
		b := rawBlk.(map[string]any)
		if b["preserved_non_text"] == true {
			preservedCount++
			if b["method"] != "preserved_non_text" || b["changed"] != false {
				t.Fatalf("unexpected preserved non-text block metadata: %+v", b)
			}
		}
	}
	if preservedCount < 5 {
		t.Fatalf("expected >=5 preserved_non_text blocks (image_url, thinking, nested image, thought, inlineData), got %d", preservedCount)
	}

	// Verify 3: Multi-turn `messages` with cross-turn code-block dedup.
	p3 := decodeToolPayload(lines[2])
	if p3["code_block_dedup_folds"].(float64) < 1 || p3["saved_tokens"].(float64) <= 0 {
		t.Fatalf("expected cross-turn code_block_dedup fold & positive savings, got %+v", p3)
	}
	msgs3 := p3["messages"].([]any)
	if len(msgs3) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(msgs3))
	}
	if msgs3[1].(map[string]any)["method"] != "code_block_dedup" {
		t.Fatalf("expected older repeated tool_result message folded via code_block_dedup, got %+v", msgs3[1])
	}
	if msgs3[2].(map[string]any)["method"] != "kept_recent_tool_result" {
		t.Fatalf("expected newest tool_result kept verbatim as kept_recent_tool_result, got %+v", msgs3[2])
	}

	// Verify 4 & 5: Invalid arguments return JSON-RPC -32602.
	for _, idx := range []int{3, 4} {
		var rpcResp struct {
			Error *mcpRPCError `json:"error"`
		}
		if err := json.Unmarshal([]byte(lines[idx]), &rpcResp); err != nil || rpcResp.Error == nil || rpcResp.Error.Code != -32602 {
			t.Fatalf("response[%d] expected -32602 error, got %s", idx, lines[idx])
		}
	}

	// Verify strictly read-only: zero server/cache/ledger state mutation.
	if costLedger.Revision() != revBefore || proxyMetrics.requestsTotal.Load() != reqsBefore {
		t.Fatalf("babel_preview_compaction mutated server telemetry state")
	}
	cacheMutex.RLock()
	cacheAfter := len(diskCache)
	cacheMutex.RUnlock()
	if cacheAfter != cacheBefore {
		t.Fatalf("babel_preview_compaction mutated diskCache (%d -> %d)", cacheBefore, cacheAfter)
	}
}

func TestMCPPreviewCompactionSecurityBoundsMapKeyRedactionAndGeminiKeys(t *testing.T) {
	isolateProxyState(t)

	const (
		keySecret   = "sk-ant-api03-mapkeysecret12345678901234"
		querySecret = "AIzaSyMapKeyQuerySecret1234567890123"
	)

	// 1. Deeply nested JSON (> maxMCPJSONDepth = 64) rejected with -32602 without stack blowup.
	deepNested := strings.Repeat("[", maxMCPJSONDepth+5) + `"x"` + strings.Repeat("]", maxMCPJSONDepth+5)
	deepLine := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"babel_preview_compaction","arguments":{"content":[{"type":"image","nested":%s}]}}}`, deepNested)

	// 2. Excess JSON nodes (> maxMCPJSONNodes = 4096) rejected with -32602.
	var manyNodes strings.Builder
	manyNodes.WriteString("[")
	for i := 0; i < maxMCPJSONNodes+20; i++ {
		if i > 0 {
			manyNodes.WriteByte(',')
		}
		manyNodes.WriteByte('1')
	}
	manyNodes.WriteString("]")
	nodesLine := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"babel_preview_compaction","arguments":{"content":[{"type":"image","arr":%s}]}}}`, manyNodes.String())

	// 3. Excess non-object items in tool_result.content[] (> maxMCPPreviewBlocks = 2048, < maxMCPJSONNodes) rejected with -32602.
	var manyScalars strings.Builder
	manyScalars.WriteString("[")
	for i := 0; i < maxMCPPreviewBlocks+5; i++ {
		if i > 0 {
			manyScalars.WriteByte(',')
		}
		manyScalars.WriteByte('0')
	}
	manyScalars.WriteString("]")
	scalarBlocksLine := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"babel_preview_compaction","arguments":{"content":[{"type":"tool_result","content":%s}]}}}`, manyScalars.String())

	// 4. Oversized raw preserved non-text payload (> maxMCPTextBytes = 4 MiB) rejected as isError=true tool error.
	oversizedBlob := strings.Repeat("A", maxMCPTextBytes+128)
	oversizedLine := mustJSONLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "babel_preview_compaction",
			"arguments": map[string]any{
				"content": []any{
					map[string]any{"type": "image", "data": oversizedBlob},
				},
			},
		},
	})

	// 5. Map-key secret redaction + Gemini camelCase/snake_case/signed/code-execution preserved blocks.
	mapKeyAndGeminiLine := mustJSONLine(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "babel_preview_compaction",
			"arguments": map[string]any{
				"content": []any{
					map[string]any{
						"type":                                      "image_url",
						keySecret:                                   "metadata",
						"https://api.example.com?key=" + querySecret: "nested",
						"image_url":                                 map[string]any{"url": "https://example.com/ok.png"},
					},
					map[string]any{"text": "Signed   text\n\n\nmust stay untouched.", "thoughtSignature": "sig-camel-1"},
					map[string]any{"text": "Signed   snake\n\n\nmust stay untouched.", "thought_signature": "sig-snake-2"},
					map[string]any{"executableCode": map[string]any{"language": "PYTHON", "code": "print(1)"}},
					map[string]any{"codeExecutionResult": map[string]any{"outcome": "OUTCOME_OK", "output": "1"}},
					map[string]any{"inline_data": map[string]any{"mime_type": "image/png", "data": "iVBORw0KGgo="}},
					map[string]any{"file_data": map[string]any{"file_uri": "gs://bucket/file.pdf"}},
					map[string]any{"function_call": map[string]any{"name": "ls", "args": map[string]any{"path": "."}}},
					map[string]any{"executable_code": map[string]any{"language": "PYTHON", "code": "print(2)"}},
					map[string]any{"code_execution_result": map[string]any{"outcome": "OUTCOME_OK", "output": "2"}},
					map[string]any{"function_response": map[string]any{"name": "ping", "response": map[string]any{"ok": true}}},
				},
			},
		},
	})

	lines, errStr, code := runMCPConversation(t, nil, deepLine, nodesLine, scalarBlocksLine, oversizedLine, mapKeyAndGeminiLine)
	if code != 0 || len(lines) != 5 {
		t.Fatalf("runMCPConversation failed: code=%d lines=%d err=%s", code, len(lines), errStr)
	}

	// Verify 1, 2, 3 -> JSON-RPC -32602.
	for _, idx := range []int{0, 1, 2} {
		var rpcResp struct {
			Error *mcpRPCError `json:"error"`
		}
		if err := json.Unmarshal([]byte(lines[idx]), &rpcResp); err != nil || rpcResp.Error == nil || rpcResp.Error.Code != -32602 {
			t.Fatalf("case[%d] expected -32602, got %s", idx, lines[idx])
		}
	}

	// Verify 4 -> oversized raw non-text payload rejected with isError=true.
	var overEnv struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[3]), &overEnv); err != nil || !overEnv.Result.IsError {
		t.Fatalf("expected isError=true for oversized non-text payload, got %s", lines[3])
	}

	// Verify 5 -> zero leaked secrets in map keys + all 11 blocks preserved untouched.
	if strings.Contains(lines[4], keySecret) || strings.Contains(lines[4], querySecret) {
		t.Fatalf("map key secret leaked in babel_preview_compaction output:\n%s", lines[4])
	}
	var env5 struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[4]), &env5); err != nil || env5.Result.IsError {
		t.Fatalf("case 5 failed: %v %s", err, lines[4])
	}
	var p5 map[string]any
	if err := json.Unmarshal([]byte(env5.Result.Content[0].Text), &p5); err != nil {
		t.Fatalf("decode p5: %v", err)
	}
	blks5 := p5["blocks"].([]any)
	if len(blks5) != 11 {
		t.Fatalf("expected 11 preserved blocks, got %d", len(blks5))
	}
	for i, rawBlk := range blks5 {
		b := rawBlk.(map[string]any)
		if b["preserved_non_text"] != true || b["method"] != "preserved_non_text" || b["changed"] != false {
			t.Fatalf("block[%d] expected preserved_non_text, got %+v", i, b)
		}
	}
	content5 := p5["content"].([]any)
	if content5[1].(map[string]any)["text"] != "Signed   text\n\n\nmust stay untouched." {
		t.Fatalf("thoughtSignature text was unexpectedly mutated: %+v", content5[1])
	}
	if content5[2].(map[string]any)["text"] != "Signed   snake\n\n\nmust stay untouched." {
		t.Fatalf("thought_signature text was unexpectedly mutated: %+v", content5[2])
	}
}
