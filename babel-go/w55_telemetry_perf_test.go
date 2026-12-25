package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

func TestW55ProxyEndToEndStageOffsetsAndBlockReasonTokens(t *testing.T) {
	isolateCompilerState(t)
	isolateProxyState(t)
	isolateAuditHistoryState(t)
	resetToolSchemaArtifactCache()
	resetToolWarmDecodeCache()
	resetToolResultMemoCache()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-w55","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":5,"total_tokens":125}}`))
	}))
	defer upstream.Close()

	cfg := Config{
		ActiveProfile: "main",
		Profiles: map[string]Profile{
			"main": {
				Name:           "main",
				UpstreamOpenAI: upstream.URL + "/v1",
				TokenEncoding:  "o200k_base",
				StrategyPreset: StrategyPresetLocalOnly,
			},
		},
	}
	if err := writeConfigFile(cfg); err != nil {
		t.Fatalf("writeConfigFile: %v", err)
	}
	proxyPolicyMu.Lock()
	proxyMode = telemetry.ProxyModeActive
	proxyDryRun = false
	proxyLocalFastPath = true
	proxyCompressToolResults = true
	proxyCompressToolDescriptions = false
	proxyToolResultDistill = "off"
	proxySkipCacheControl = true
	proxyAsyncWarmup = false
	proxyMinRunes = 80
	proxyToolResultKeepRecent = 2
	proxyPolicyMu.Unlock()

	sysPrompt := strings.Repeat("Please note that you need to carefully inspect every single file in the repository and verify all invariants prior to making any changes.    \n\n\n", 4)
	toolResultOld := "{\n  \"status\": \"ok\",\n  \"items\": [\n    {\"id\": 1, \"name\": \"alpha\", \"detail\": \"verbose payload entry number one\"},\n    {\"id\": 2, \"name\": \"beta\", \"detail\": \"verbose payload entry number two\"},\n    {\"id\": 3, \"name\": \"gamma\", \"detail\": \"verbose payload entry number three\"}\n  ]\n}"
	payloadObj := map[string]any{
		"model": "gpt-4o-mini",
		"messages": []any{
			map[string]any{"role": "system", "content": sysPrompt},
			map[string]any{"role": "user", "content": "Diagnose the failing test suite."},
			map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{
						"id":   "call_1",
						"type": "function",
						"function": map[string]any{
							"name":      "read_status",
							"arguments": `{"path":"status.json"}`,
						},
					},
				},
			},
			map[string]any{"role": "tool", "tool_call_id": "call_1", "content": toolResultOld},
			map[string]any{
				"role": "assistant",
				"tool_calls": []any{
					map[string]any{
						"id":   "call_2",
						"type": "function",
						"function": map[string]any{
							"name":      "read_status",
							"arguments": `{"path":"latest.json"}`,
						},
					},
				},
			},
			map[string]any{"role": "tool", "tool_call_id": "call_2", "content": `{"status":"latest"}`},
			map[string]any{"role": "assistant", "content": "Checking next file."},
			map[string]any{"role": "user", "content": "Now summarize the findings."},
			map[string]any{"role": "assistant", "content": "Working on it."},
			map[string]any{"role": "user", "content": "Proceed."},
		},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "read_status",
					"description": "Read status JSON file.",
					"parameters": map[string]any{
						"$schema":     "https://json-schema.org/draft/2020-12/schema",
						"type":        "object",
						"description": "",
						"title":       "",
						"examples":    []any{},
						"properties": map[string]any{
							"path": map[string]any{
								"type":        "string",
								"description": "",
								"title":       "",
							},
						},
					},
				},
			},
		},
	}
	rawBody, err := json.Marshal(payloadObj)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	runMode := func(mode telemetry.ProxyMode, wantToolsReason telemetry.ReasonCode) ProxyLog {
		t.Helper()
		proxyPolicyMu.Lock()
		proxyMode = mode
		proxyDryRun = mode == telemetry.ProxyModeDryRun
		proxyPolicyMu.Unlock()
		clearProxyLogs()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rawBody))
		req.Header.Set("Authorization", "Bearer test-upstream-key")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		openAIProxyHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("mode=%s status=%d body=%s", mode, rec.Code, rec.Body.String())
		}

		logsMutex.RLock()
		defer logsMutex.RUnlock()
		if len(proxyLogs) == 0 {
			t.Fatalf("mode=%s expected proxy logs", mode)
		}
		entry := proxyLogs[0]

		// 1. Verify StageTiming.StartOffsetMs invariants: executed monotonic >= 0, unexecuted == 0.
		if len(entry.Stages) == 0 {
			t.Fatalf("mode=%s expected populated stages", mode)
		}
		var prevExecOffset float64 = -1
		var sawExtract, sawLocal, sawUpstream, sawUnexecuted bool
		for _, st := range entry.Stages {
			if !st.Executed {
				sawUnexecuted = true
				if st.StartOffsetMs != 0 {
					t.Fatalf("mode=%s unexecuted stage %s fabricated StartOffsetMs=%v", mode, st.Name, st.StartOffsetMs)
				}
				continue
			}
			if st.StartOffsetMs < 0 {
				t.Fatalf("mode=%s stage %s negative StartOffsetMs=%v", mode, st.Name, st.StartOffsetMs)
			}
			if prevExecOffset >= 0 && st.StartOffsetMs < prevExecOffset {
				t.Fatalf("mode=%s non-monotonic executed stage %s offset=%v < prev=%v (stages=%+v)", mode, st.Name, st.StartOffsetMs, prevExecOffset, entry.Stages)
			}
			prevExecOffset = st.StartOffsetMs
			switch st.Name {
			case "extract_blocks":
				sawExtract = true
			case "local_compress":
				sawLocal = true
			case "upstream_forward":
				sawUpstream = true
			}
		}
		if !sawExtract || !sawLocal || !sawUpstream || !sawUnexecuted {
			t.Fatalf("mode=%s missing expected stage observations: extract=%v local=%v upstream=%v unexec=%v stages=%+v", mode, sawExtract, sawLocal, sawUpstream, sawUnexecuted, entry.Stages)
		}

		// 2. Verify BlockReason.OrigTokens and SavedTokens on system, tool_result, and local_tool_schema.
		var sawSystem, sawToolResult, sawToolsSchema bool
		for _, br := range entry.BlockReasons {
			if br.OrigTokens <= 0 {
				t.Fatalf("mode=%s block_reason %+v missing positive orig_tokens", mode, br)
			}
			if br.SavedTokens < 0 || br.SavedTokens > br.OrigTokens {
				t.Fatalf("mode=%s block_reason %+v invalid saved_tokens", mode, br)
			}
			switch {
			case br.Role == "system":
				sawSystem = true
				if br.SavedTokens <= 0 {
					t.Fatalf("mode=%s expected system block saved_tokens > 0, got %+v", mode, br)
				}
			case br.Role == "tool_result":
				sawToolResult = true
				if br.SavedTokens <= 0 {
					t.Fatalf("mode=%s expected tool_result block saved_tokens > 0, got %+v", mode, br)
				}
			case br.Role == "tools" && br.Strategy == "local_tool_schema":
				sawToolsSchema = true
				if br.ReasonCode != wantToolsReason || br.SavedTokens <= 0 {
					t.Fatalf("mode=%s unexpected tools schema block_reason: %+v", mode, br)
				}
			}
		}
		if !sawSystem || !sawToolResult || !sawToolsSchema {
			t.Fatalf("mode=%s missing expected block_reasons (sys=%v tool_result=%v tools=%v): %+v", mode, sawSystem, sawToolResult, sawToolsSchema, entry.BlockReasons)
		}
		return entry
	}

	liveEntry := runMode(telemetry.ProxyModeActive, telemetry.ReasonAdoptedLocal)
	_ = runMode(telemetry.ProxyModeDryRun, telemetry.ReasonDryRun)

	// 3. Verify proxy_logs exact-cap slice sharing + redaction + audit_history preserve new fields.
	ids := []string{"w55-log-1", "w55-log-2"}
	for _, id := range ids {
		insertProxyLog(ProxyLog{
			ID:       id,
			Protocol: "openai",
			Role:     "system",
			Decision: "local_fast",
			Original: "orig",
			Compiled: "comp",
		})
	}
	secret := "sk-1234567890abcdef1234567890"
	upd := inspectorUpdatePayload{
		RequestID:    "req-w55-preserve",
		ReasonCode:   telemetry.ReasonAdoptedLocal,
		BlockReasons: []telemetry.BlockReason{{Role: "tool:" + secret, Strategy: "local_tool_schema", ReasonCode: telemetry.ReasonAdoptedLocal, OrigTokens: 420, SavedTokens: 120}},
		Stages:       []telemetry.StageTiming{{Name: "local_compress", Executed: true, Status: "passed", StartOffsetMs: 1.25, DurationMs: 0.4}},
	}
	enrichProxyLogsInspector(ids, upd)

	logsMutex.RLock()
	var l0, l1 ProxyLog
	for _, l := range proxyLogs {
		if l.ID == ids[0] {
			l0 = l
		} else if l.ID == ids[1] {
			l1 = l
		}
	}
	logsMutex.RUnlock()

	if l0.BlockReasons[0].OrigTokens != 420 || l0.BlockReasons[0].SavedTokens != 120 {
		t.Fatalf("proxy_logs lost BlockReason token counts after redaction: %+v", l0.BlockReasons[0])
	}
	if strings.Contains(l0.BlockReasons[0].Role, secret) {
		t.Fatalf("expected secret redacted in BlockReason.Role: %q", l0.BlockReasons[0].Role)
	}
	if l0.Stages[0].StartOffsetMs != 1.25 {
		t.Fatalf("proxy_logs lost StageTiming.StartOffsetMs: %+v", l0.Stages[0])
	}
	if &l0.BlockReasons[0] != &l1.BlockReasons[0] || cap(l0.BlockReasons) != len(l0.BlockReasons) {
		t.Fatalf("expected shared exact-cap BlockReasons across sibling proxyLogs")
	}
	if &l0.Stages[0] != &l1.Stages[0] || cap(l0.Stages) != len(l0.Stages) {
		t.Fatalf("expected shared exact-cap Stages across sibling proxyLogs")
	}

	auditHistory.mu.RLock()
	idx, ok := auditHistory.idIndex[ids[0]]
	if !ok {
		auditHistory.mu.RUnlock()
		t.Fatalf("missing audit history entry for %s", ids[0])
	}
	hist := auditHistory.entries[idx]
	auditHistory.mu.RUnlock()
	if len(hist.BlockReasons) != 1 || hist.BlockReasons[0].OrigTokens != 420 || hist.BlockReasons[0].SavedTokens != 120 {
		t.Fatalf("audit_history lost BlockReason token counts: %+v", hist.BlockReasons)
	}
	if len(hist.Stages) != 1 || hist.Stages[0].StartOffsetMs != 1.25 {
		t.Fatalf("audit_history lost StageTiming.StartOffsetMs: %+v", hist.Stages)
	}

	// Verify clamping in recordRequestBlockReasonWithTokens.
	tr := newRequestUsageTracker(time.Now())
	tctx := withRequestUsageTracker(context.Background(), tr)
	recordRequestBlockReasonWithTokens(tctx, "user", "local_fast", telemetry.ReasonAdoptedLocal, "ok", "local_guards", -5, -1)
	recordRequestBlockReasonWithTokens(tctx, "user", "local_fast", telemetry.ReasonAdoptedLocal, "ok", "local_guards", 100, 250)
	recordRequestBlockReasonWithTokens(tctx, "user", "local_fast", telemetry.ReasonAdoptedLocal, "ok", "local_guards", 0, 42)
	snap := tr.snapshotObservations()
	if snap.blockReasons[0].OrigTokens != 0 || snap.blockReasons[0].SavedTokens != 0 {
		t.Fatalf("expected negative token counts clamped to 0, got %+v", snap.blockReasons[0])
	}
	if snap.blockReasons[1].OrigTokens != 100 || snap.blockReasons[1].SavedTokens != 100 {
		t.Fatalf("expected saved_tokens > orig_tokens clamped to orig_tokens, got %+v", snap.blockReasons[1])
	}
	if snap.blockReasons[2].OrigTokens != 0 || snap.blockReasons[2].SavedTokens != 0 {
		t.Fatalf("expected saved_tokens > 0 with orig_tokens == 0 clamped to 0, got %+v", snap.blockReasons[2])
	}
	_ = liveEntry
}

func TestW55MeasurePrunedToolsArtifactRawSpanParityAndMutationInvariant(t *testing.T) {
	resetToolSchemaArtifactCache()
	resetToolWarmDecodeCache()

	makeTools := func(desc string) []any {
		return []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "read_file",
					"description": desc,
					"parameters": map[string]any{
						"$schema":     "https://json-schema.org/draft/2020-12/schema",
						"type":        "object",
						"description": "",
						"examples":    []any{},
						"properties": map[string]any{
							"path": map[string]any{
								"type":        "string",
								"description": "",
								"title":       "",
							},
						},
					},
				},
			},
		}
	}

	origDesc := "Read a file from the local workspace directory."
	rawSpan, err := marshalProxyValue(makeTools(origDesc))
	if err != nil {
		t.Fatalf("marshal rawSpan: %v", err)
	}
	knownOrigTok := countProxyTokens(string(rawSpan), "o200k_base")

	for _, cloneFirst := range []bool{false, true} {
		tNoRaw := makeTools(origDesc)
		tWithRaw := makeTools(origDesc)

		o1, s1, b1, a1, _, ok1 := measurePrunedToolsArtifactCoreWithRaw(context.Background(), tNoRaw, cloneFirst, true, false, "o200k_base", true, 0, nil, true, true)
		o2, s2, b2, a2, _, ok2 := measurePrunedToolsArtifactCoreWithRaw(context.Background(), tWithRaw, cloneFirst, true, false, "o200k_base", true, knownOrigTok, rawSpan, true, true)
		if !ok1 || !ok2 {
			t.Fatalf("cloneFirst=%v expected both ok=true, got ok1=%v ok2=%v", cloneFirst, ok1, ok2)
		}
		if o1 != o2 || s1 != s2 || b1 != b2 || !bytes.Equal(a1, a2) {
			t.Fatalf("cloneFirst=%v mismatch:\nnoRaw=(%d,%d,lenB=%d,lenA=%d)\nwithRaw=(%d,%d,lenB=%d,lenA=%d)",
				cloneFirst, o1, s1, len(b1), len(a1), o2, s2, len(b2), len(a2))
		}
	}

	// Mutation invariant: if earlier code mutated tool descriptions (toolsMutatedEarlier=true),
	// compactUnprotectedToolSchemasFast MUST NOT return stale rawToolsSpan or stale knownOrigTok.
	mutatedDesc := "Read workspace file."
	mutatedTools := makeTools(mutatedDesc)
	mutatedPayload := map[string]any{"model": "gpt-4o", "tools": mutatedTools}
	toolsHash := sha256.Sum256(rawSpan)

	mutOrig, mutSaved, mutBefore, mutAfter, _, _, mutOK := compactUnprotectedToolSchemasFast(
		context.Background(), "openai", mutatedPayload, true, false, "o200k_base", true,
		toolsHash, rawSpan, true, true, true, knownOrigTok, nil,
	)
	if !mutOK || mutSaved <= 0 {
		t.Fatalf("expected mutated schema pruning to succeed, got ok=%v saved=%d", mutOK, mutSaved)
	}
	if strings.Contains(mutBefore, origDesc) || !strings.Contains(mutBefore, mutatedDesc) {
		t.Fatalf("toolsMutatedEarlier=true returned stale beforeJSON: %s", mutBefore)
	}
	if mutOrig == knownOrigTok {
		t.Fatalf("toolsMutatedEarlier=true reused stale knownOrigTok=%d", knownOrigTok)
	}
	if !strings.Contains(mutAfter, mutatedDesc) {
		t.Fatalf("expected afterJSON to preserve mutated description: %s", mutAfter)
	}
}

func TestW55RecordWithEpochLazySHA256Parity(t *testing.T) {
	// 1. Same-length different strings MUST NOT collide or trigger SHA-256.
	sameLenA := strings.Repeat("alpha-log-line-0123456789\n", 12) + "END_A"
	sameLenB := strings.Repeat("alpha-log-line-0123456789\n", 12) + "END_B"
	if len(sameLenA) != len(sameLenB) {
		t.Fatalf("expected identical byte lengths, got %d vs %d", len(sameLenA), len(sameLenB))
	}
	uniqueLen := strings.Repeat("unique-length-output-line\n", 15)

	for _, distillMode := range []string{"off", "epoch"} {
		tracker := newProxyToolResultTrackerWithMode(true, distillMode)
		blocks := []proxyTextBlock{
			{role: "tool_result", text: sameLenA, localOnly: true},
			{role: "tool_result", text: sameLenB, localOnly: true},
			{role: "tool_result", text: uniqueLen, localOnly: true},
		}
		ep := 0
		if distillMode == "epoch" {
			ep = 1
		}
		tracker.recordWithEpoch(sameLenA, 1, 1, "c1", "shell", distillMode, ep, 0)
		tracker.recordWithEpoch(sameLenB, 2, 2, "c2", "shell", distillMode, ep, 1)
		tracker.recordWithEpoch(uniqueLen, 3, 3, "c3", "shell", distillMode, ep, 2)

		for i := range tracker.occurs {
			if tracker.occurs[i].hasSHA256 {
				t.Fatalf("mode=%s occur %d eagerly hashed SHA-256", distillMode, i)
			}
		}
		tracker.resolveDuplicatesContext(context.Background(), &blocks, "o200k_base")
		for i := range blocks {
			if blocks[i].precompiled != "" {
				t.Fatalf("mode=%s unexpected duplicate fold on distinct string idx=%d: %q", distillMode, i, blocks[i].precompiled)
			}
		}
		for i := range tracker.occurs {
			if tracker.occurs[i].hasSHA256 {
				t.Fatalf("mode=%s occur %d computed SHA-256 despite zero duplicates", distillMode, i)
			}
		}
		if tracker.occurs[2].hasFastHash {
			t.Fatalf("mode=%s unique-length occur unexpectedly computed maphash", distillMode)
		}
	}

	// 2. Exact duplicates across 3 turns: verify byte-identical sha256: backref and anchor hash caching.
	dupText := strings.Repeat("duplicate-tool-output-row-value=42\n", 16)
	wantSum := sha256.Sum256([]byte(dupText))
	wantHex := "sha256:" + hex.EncodeToString(wantSum[:4])

	for _, distillMode := range []string{"off", "epoch"} {
		tracker := newProxyToolResultTrackerWithMode(true, distillMode)
		blocks := []proxyTextBlock{
			{role: "tool_result", text: dupText, localOnly: true},
			{role: "tool_result", text: dupText, localOnly: true},
			{role: "tool_result", text: dupText, localOnly: true},
		}
		ep := 0
		if distillMode == "epoch" {
			ep = 1
		}
		tracker.recordWithEpoch(dupText, 1, 1, "c1", "read_file", distillMode, ep, 0)
		tracker.recordWithEpoch(dupText, 2, 2, "c2", "read_file", distillMode, ep, 1)
		tracker.recordWithEpoch(dupText, 3, 3, "c3", "read_file", distillMode, ep, 2)

		tracker.resolveDuplicatesContext(context.Background(), &blocks, "o200k_base")
		if blocks[2].precompiled != "" {
			t.Fatalf("mode=%s newest anchor block should remain verbatim, got %q", distillMode, blocks[2].precompiled)
		}
		for _, idx := range []int{0, 1} {
			if !strings.Contains(blocks[idx].precompiled, wantHex) {
				t.Fatalf("mode=%s block %d missing exact %s backref: %q", distillMode, idx, wantHex, blocks[idx].precompiled)
			}
			if !strings.Contains(blocks[idx].precompiled, "call_id=c3 turn=3") {
				t.Fatalf("mode=%s block %d missing expected anchor target: %q", distillMode, idx, blocks[idx].precompiled)
			}
		}
		if !tracker.occurs[2].hasSHA256 || tracker.occurs[2].sha256Hash != wantSum {
			t.Fatalf("mode=%s expected anchor SHA-256 cached on occurs[2]", distillMode)
		}
	}
}

func TestW55DecodeProxyPayloadFastPathLosslessProtocolParity(t *testing.T) {
	largeSig := strings.Repeat("ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/", 200)
	largeB64 := strings.Repeat("iVBORw0KGgoAAAANSUhEUgAA", 300)
	longToolOut := strings.Repeat("gemini tool output line with key=value\n", 10)
	longUserPrompt := strings.Repeat("Please analyze the protocol behavior and keep every exact token intact. ", 4)

	cases := []struct {
		name    string
		adapter proxyProtocolAdapter
		raw     string
	}{
		{
			name:    "anthropic_thinking_signature_image_cache_control",
			adapter: anthropicProxyAdapter,
			raw: `{
				"model":"claude-sonnet-4",
				"max_tokens":4096,
				"system":"You are a careful engineer.",
				"messages":[
					{"role":"user","content":[{"type":"text","text":"Cached prefix prompt","cache_control":{"type":"ephemeral"}},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + largeB64 + `"}}]},
					{"role":"assistant","content":[
						{"type":"thinking","thinking":"Step 1: inspect files carefully.","signature":"` + largeSig + `"},
						{"type":"redacted_thinking","data":"` + largeSig + `"},
						{"type":"tool_use","id":"tu_1","name":"read_file","input":{"path":"a.go","limit":100}}
					]},
					{"role":"user","content":[
						{"type":"tool_result","tool_use_id":"tu_1","content":"` + strings.ReplaceAll(longToolOut, "\n", `\n`) + `","cache_control":null},
						{"type":"text","text":"` + longUserPrompt + `"}
					]}
				]
			}`,
		},
		{
			name:    "openai_chat_reasoning_and_tool_calls",
			adapter: openAIProxyAdapter,
			raw: `{
				"model":"deepseek-reasoner",
				"messages":[
					{"role":"system","content":"` + longUserPrompt + `"},
					{"role":"assistant","reasoning_content":"chain of thought line 1\nline 2","reasoning":"alt reasoning","tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{\"cmd\":\"go test\"}"}}]},
					{"role":"tool","tool_call_id":"c1","content":"` + strings.ReplaceAll(longToolOut, "\n", `\n`) + `"},
					{"role":"user","content":"Final question"}
				]
			}`,
		},
		{
			name:    "openai_responses_encrypted_reasoning",
			adapter: openAIResponsesProxyAdapter,
			raw: `{
				"model":"o3",
				"instructions":"` + longUserPrompt + `",
				"input":[
					{"type":"reasoning","encrypted_content":"` + largeSig + `","summary":[{"type":"summary_text","text":"Thought summary"}]},
					{"type":"function_call","call_id":"fc_1","name":"search","arguments":"{\"q\":\"babel\"}"},
					{"type":"function_call_output","call_id":"fc_1","output":"` + strings.ReplaceAll(longToolOut, "\n", `\n`) + `"},
					{"type":"message","role":"user","content":[{"type":"input_text","text":"Continue.","cache_control":{"type":"ephemeral"}}]}
				]
			}`,
		},
		{
			name:    "gemini_arbitrary_function_response_keys",
			adapter: geminiProxyAdapter,
			raw: `{
				"contents":[
					{"role":"model","parts":[{"functionCall":{"id":"g1","name":"fetch","args":{"url":"https://example.com","retries":3}}}]},
					{"role":"user","parts":[
						{"inline_data":{"mime_type":"image/png","data":"` + largeB64 + `"}},
						{"functionResponse":{"id":"g1","name":"fetch","response":{"data":"` + strings.ReplaceAll(longToolOut, "\n", `\n`) + `","signature":"` + strings.ReplaceAll(longToolOut, "\n", `\n`) + `","reasoning":"` + strings.ReplaceAll(longToolOut, "\n", `\n`) + `"}}}
					]},
					{"role":"user","parts":[{"text":"` + longUserPrompt + `"}]}
				]
			}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rawBytes := []byte(tc.raw)
			stdPayload, err := decodeProxyPayload(rawBytes)
			if err != nil {
				t.Fatalf("decodeProxyPayload: %v", err)
			}
			fastPayload, _, err := decodeProxyPayloadWithToolsFastPath(rawBytes, nil)
			if err != nil {
				t.Fatalf("decodeProxyPayloadWithToolsFastPath: %v", err)
			}

			// 1. Round-trip marshal parity (semantically identical JSON).
			stdOut, err := marshalProxyPayload(stdPayload)
			if err != nil {
				t.Fatalf("marshal stdPayload: %v", err)
			}
			fastOut, err := marshalProxyPayload(fastPayload)
			if err != nil {
				t.Fatalf("marshal fastPayload: %v", err)
			}
			var stdObj, fastObj any
			if err := json.Unmarshal(stdOut, &stdObj); err != nil {
				t.Fatalf("unmarshal stdOut: %v", err)
			}
			if err := json.Unmarshal(fastOut, &fastObj); err != nil {
				t.Fatalf("unmarshal fastOut: %v", err)
			}
			if !reflect.DeepEqual(stdObj, fastObj) {
				t.Fatalf("round-trip JSON mismatch:\nstd=%s\nfast=%s", string(stdOut), string(fastOut))
			}

			// 2. Adapter collectBlocks parity (exact token counts, blocks, cache_control, tool calls).
			opts := proxyCollectOptions{
				ctx:                      context.Background(),
				skipCacheControl:         true,
				compressToolResults:      true,
				compressToolDescriptions: false,
				toolResultDistill:        "off",
				toolResultKeepRecent:     0,
				toolResultKeepRecentSet:  true,
				tokenEncoding:            "o200k_base",
			}
			var stdBlocks, fastBlocks []proxyTextBlock
			var stdOrig, stdComp, fastOrig, fastComp int
			tc.adapter.collectBlocks(stdPayload, opts, &stdBlocks, &stdOrig, &stdComp)
			tc.adapter.collectBlocks(fastPayload, opts, &fastBlocks, &fastOrig, &fastComp)

			if stdOrig != fastOrig || stdComp != fastComp {
				t.Fatalf("token count mismatch: std=(%d,%d) fast=(%d,%d)", stdOrig, stdComp, fastOrig, fastComp)
			}
			if len(stdBlocks) != len(fastBlocks) {
				t.Fatalf("collected block count mismatch: std=%d fast=%d", len(stdBlocks), len(fastBlocks))
			}
			for i := range stdBlocks {
				if stdBlocks[i].role != fastBlocks[i].role || stdBlocks[i].text != fastBlocks[i].text || stdBlocks[i].precompiled != fastBlocks[i].precompiled {
					t.Fatalf("block %d mismatch:\nstd=%+v\nfast=%+v", i, stdBlocks[i], fastBlocks[i])
				}
			}
		})
	}

	// 3. Invalid JSON inside skipped fields MUST still be rejected.
	invalidPayloads := []string{
		`{"messages":[{"role":"assistant","signature":"bad\xescape"}]}`,
		"{\"messages\":[{\"role\":\"assistant\",\"reasoning_content\":\"raw\x01ctrl\"}]}",
		`{"messages":[{"role":"user","content":[{"type":"image","source":{"broken":}}]}]}`,
		`{"messages":[{"role":"user","cache_control":{"type":}]}`,
	}
	for i, bad := range invalidPayloads {
		if _, _, err := decodeProxyPayloadWithToolsFastPath([]byte(bad), nil); err == nil {
			t.Fatalf("invalid payload %d unexpectedly accepted: %q", i, bad)
		}
	}
}
