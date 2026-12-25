package evalrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type crossProtoSSEFrame struct {
	Event string
	Data  string
}

func parseCrossProtoSSEFrames(raw []byte) []crossProtoSSEFrame {
	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	var frames []crossProtoSSEFrame
	var curEvent string
	var dataLines []string

	flush := func() {
		if curEvent == "" && len(dataLines) == 0 {
			return
		}
		frames = append(frames, crossProtoSSEFrame{
			Event: curEvent,
			Data:  strings.Join(dataLines, "\n"),
		})
		curEvent = ""
		dataLines = nil
	}

	for _, line := range strings.Split(normalized, "\n") {
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			curEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			val := strings.TrimPrefix(line, "data:")
			if strings.HasPrefix(val, " ") {
				val = val[1:]
			}
			dataLines = append(dataLines, val)
		}
	}
	flush()
	return frames
}

type parsedAnthropicToolUse struct {
	ID       string
	Name     string
	InputRaw string
	Input    Record
}

type parsedAnthropicStream struct {
	Events      []string
	Thinking    string
	Text        string
	ToolUses    []parsedAnthropicToolUse
	StopReason  string
	InputTokens int64
	CacheRead   int64
	OutputToks  int64
}

func verifyAndParseAnthropicSSE(t *testing.T, raw []byte) parsedAnthropicStream {
	t.Helper()
	frames := parseCrossProtoSSEFrames(raw)
	if len(frames) < 3 {
		t.Fatalf("expected >=3 Anthropic SSE frames, got %d:\n%s", len(frames), string(raw))
	}
	var out parsedAnthropicStream
	var thinkBuf, textBuf strings.Builder

	type activeBlock struct {
		index    int64
		kind     string
		toolID   string
		toolName string
		jsonBuf  strings.Builder
	}
	var open *activeBlock
	nextIdx := int64(0)
	sawStart := false
	sawDelta := false
	sawStop := false

	for i, fr := range frames {
		out.Events = append(out.Events, fr.Event)
		doc, err := DecodeRecord([]byte(fr.Data))
		if err != nil {
			t.Fatalf("Anthropic SSE frame %d (%s) invalid JSON: %v\nraw=%s", i, fr.Event, err, fr.Data)
		}
		if gotType := textValue(doc["type"]); gotType != fr.Event {
			t.Fatalf("Anthropic SSE frame %d event=%q mismatches payload type=%q", i, fr.Event, gotType)
		}
		switch fr.Event {
		case "message_start":
			if i != 0 {
				t.Fatalf("message_start must be first event, found at index %d", i)
			}
			sawStart = true
			if msg := object(doc["message"]); msg != nil {
				if u := object(msg["usage"]); u != nil {
					if v, ok := integer(u["input_tokens"]); ok {
						out.InputTokens = v
					}
					if v, ok := integer(u["cache_read_input_tokens"]); ok {
						out.CacheRead = v
					}
				}
			}
		case "content_block_start":
			if !sawStart || sawDelta || sawStop {
				t.Fatalf("content_block_start out of order at frame %d (events=%v)", i, out.Events)
			}
			if open != nil {
				t.Fatalf("content_block_start arrived while block %d still open", open.index)
			}
			idx, ok := integer(doc["index"])
			if !ok || idx != nextIdx {
				t.Fatalf("content_block_start index=%v; want sequential %d", doc["index"], nextIdx)
			}
			nextIdx++
			cb := object(doc["content_block"])
			if cb == nil {
				t.Fatalf("content_block_start missing content_block object")
			}
			open = &activeBlock{
				index:    idx,
				kind:     textValue(cb["type"]),
				toolID:   textValue(cb["id"]),
				toolName: textValue(cb["name"]),
			}
		case "content_block_delta":
			if open == nil {
				t.Fatalf("content_block_delta arrived with no open block at frame %d", i)
			}
			idx, ok := integer(doc["index"])
			if !ok || idx != open.index {
				t.Fatalf("content_block_delta index=%v mismatches open block %d", doc["index"], open.index)
			}
			delta := object(doc["delta"])
			if delta == nil {
				t.Fatalf("content_block_delta missing delta object")
			}
			switch textValue(delta["type"]) {
			case "thinking_delta":
				if open.kind != "thinking" {
					t.Fatalf("thinking_delta inside %q block", open.kind)
				}
				thinkBuf.WriteString(textValue(delta["thinking"]))
			case "text_delta":
				if open.kind != "text" {
					t.Fatalf("text_delta inside %q block", open.kind)
				}
				textBuf.WriteString(textValue(delta["text"]))
			case "input_json_delta":
				if open.kind != "tool_use" {
					t.Fatalf("input_json_delta inside %q block", open.kind)
				}
				open.jsonBuf.WriteString(textValue(delta["partial_json"]))
			default:
				t.Fatalf("unexpected Anthropic delta type %q", textValue(delta["type"]))
			}
		case "content_block_stop":
			if open == nil {
				t.Fatalf("content_block_stop arrived with no open block at frame %d", i)
			}
			idx, ok := integer(doc["index"])
			if !ok || idx != open.index {
				t.Fatalf("content_block_stop index=%v mismatches open block %d", doc["index"], open.index)
			}
			if open.kind == "tool_use" {
				rawArgs := open.jsonBuf.String()
				if strings.TrimSpace(rawArgs) == "" {
					rawArgs = "{}"
				}
				parsedArgs, err := DecodeRecord([]byte(rawArgs))
				if err != nil {
					t.Fatalf("tool_use %q (%s) accumulated invalid JSON input %q: %v", open.toolName, open.toolID, rawArgs, err)
				}
				out.ToolUses = append(out.ToolUses, parsedAnthropicToolUse{
					ID:       open.toolID,
					Name:     open.toolName,
					InputRaw: rawArgs,
					Input:    parsedArgs,
				})
			}
			open = nil
		case "message_delta":
			if !sawStart || open != nil || sawStop {
				t.Fatalf("message_delta out of order at frame %d (open=%v events=%v)", i, open != nil, out.Events)
			}
			sawDelta = true
			if d := object(doc["delta"]); d != nil {
				out.StopReason = textValue(d["stop_reason"])
			}
			if u := object(doc["usage"]); u != nil {
				if v, ok := integer(u["input_tokens"]); ok {
					out.InputTokens = v
				}
				if v, ok := integer(u["cache_read_input_tokens"]); ok {
					out.CacheRead = v
				}
				if v, ok := integer(u["output_tokens"]); ok {
					out.OutputToks = v
				}
			}
		case "message_stop":
			if !sawStart || !sawDelta || open != nil {
				t.Fatalf("message_stop out of order at frame %d (events=%v)", i, out.Events)
			}
			sawStop = true
		}
	}

	if !sawStart || !sawDelta || !sawStop || open != nil {
		t.Fatalf("incomplete Anthropic SSE lifecycle: start=%v delta=%v stop=%v open=%v events=%v",
			sawStart, sawDelta, sawStop, open != nil, out.Events)
	}
	if out.Events[len(out.Events)-1] != "message_stop" {
		t.Fatalf("expected final Anthropic SSE event message_stop, got %q", out.Events[len(out.Events)-1])
	}
	out.Thinking = thinkBuf.String()
	out.Text = textBuf.String()
	return out
}

type parsedResponsesStream struct {
	Events          []string
	TextDeltas      string
	ToolArgDeltas   map[string]string
	CompletedOutput []Record
	Usage           Record
}

func verifyAndParseResponsesSSE(t *testing.T, raw []byte) parsedResponsesStream {
	t.Helper()
	frames := parseCrossProtoSSEFrames(raw)
	if len(frames) < 2 {
		t.Fatalf("expected >=2 Responses SSE frames, got %d:\n%s", len(frames), string(raw))
	}
	out := parsedResponsesStream{
		ToolArgDeltas: make(map[string]string),
	}
	var textBuf strings.Builder
	sawCreated := false
	sawCompleted := false

	for i, fr := range frames {
		out.Events = append(out.Events, fr.Event)
		doc, err := DecodeRecord([]byte(fr.Data))
		if err != nil {
			t.Fatalf("Responses SSE frame %d (%s) invalid JSON: %v\nraw=%s", i, fr.Event, err, fr.Data)
		}
		if gotType := textValue(doc["type"]); gotType != fr.Event {
			t.Fatalf("Responses SSE frame %d event=%q mismatches payload type=%q", i, fr.Event, gotType)
		}
		switch fr.Event {
		case "response.created":
			if i != 0 {
				t.Fatalf("response.created must be first event, found at index %d", i)
			}
			sawCreated = true
		case "response.output_text.delta":
			textBuf.WriteString(textValue(doc["delta"]))
		case "response.function_call_arguments.delta":
			callID := textValue(doc["call_id"])
			out.ToolArgDeltas[callID] += textValue(doc["delta"])
		case "response.completed":
			sawCompleted = true
			respObj := object(doc["response"])
			if respObj == nil {
				t.Fatalf("response.completed missing response object")
			}
			if textValue(respObj["status"]) != "completed" {
				t.Fatalf("response.completed status=%q; want completed", textValue(respObj["status"]))
			}
			for _, item := range array(respObj["output"]) {
				if im := object(item); im != nil {
					out.CompletedOutput = append(out.CompletedOutput, im)
				}
			}
			out.Usage = object(respObj["usage"])
		}
	}
	if !sawCreated || !sawCompleted {
		t.Fatalf("incomplete Responses SSE stream: created=%v completed=%v events=%v", sawCreated, sawCompleted, out.Events)
	}
	if out.Events[len(out.Events)-1] != "response.completed" {
		t.Fatalf("expected final Responses SSE event response.completed, got %q", out.Events[len(out.Events)-1])
	}
	out.TextDeltas = textBuf.String()
	return out
}

type parsedGeminiStream struct {
	ChunkCount    int
	Thinking      string
	Text          string
	FunctionCalls []Record
	FinishReason  string
	UsageMetadata Record
}

func verifyAndParseGeminiSSE(t *testing.T, raw []byte) parsedGeminiStream {
	t.Helper()
	frames := parseCrossProtoSSEFrames(raw)
	if len(frames) == 0 {
		t.Fatalf("expected >=1 Gemini SSE chunks, got 0:\n%s", string(raw))
	}
	var out parsedGeminiStream
	var thinkBuf, textBuf strings.Builder

	for i, fr := range frames {
		doc, err := DecodeRecord([]byte(fr.Data))
		if err != nil {
			t.Fatalf("Gemini SSE chunk %d invalid JSON: %v\nraw=%s", i, err, fr.Data)
		}
		cands := array(doc["candidates"])
		if len(cands) == 0 {
			t.Fatalf("Gemini SSE chunk %d missing candidates[0]: %s", i, fr.Data)
		}
		cand0 := object(cands[0])
		content := object(cand0["content"])
		if content == nil {
			t.Fatalf("Gemini SSE chunk %d missing candidates[0].content: %s", i, fr.Data)
		}
		if _, hasParts := content["parts"]; !hasParts {
			t.Fatalf("Gemini SSE chunk %d missing candidates[0].content.parts: %s", i, fr.Data)
		}
		for _, rp := range array(content["parts"]) {
			pm := object(rp)
			if pm == nil {
				continue
			}
			if fc := object(pm["functionCall"]); fc != nil {
				out.FunctionCalls = append(out.FunctionCalls, fc)
			} else if thought, _ := pm["thought"].(bool); thought {
				thinkBuf.WriteString(textValue(pm["text"]))
			} else if txt := textValue(pm["text"]); txt != "" {
				textBuf.WriteString(txt)
			}
		}
		if frReason := textValue(cand0["finishReason"]); frReason != "" {
			out.FinishReason = frReason
		}
		if um := object(doc["usageMetadata"]); um != nil {
			out.UsageMetadata = um
		}
		out.ChunkCount++
	}
	if out.FinishReason == "" {
		t.Fatalf("Gemini SSE stream missing finishReason:\n%s", string(raw))
	}
	if out.UsageMetadata == nil {
		t.Fatalf("Gemini SSE stream missing usageMetadata:\n%s", string(raw))
	}
	out.Thinking = thinkBuf.String()
	out.Text = textBuf.String()
	return out
}

func crossProtoGoSourceFixture(version int) string {
	var b strings.Builder
	lines := []string{
		"// Copyright 2026 Acme Router Core - deterministic engine snapshot",
		"package router",
		"",
		"import (",
		"\t\"context\"",
		"\t\"errors\"",
		"\t\"sync\"",
		"\t\"time\"",
		")",
		"",
		"var ErrNoHealthyBackend = errors.New(\"router: no healthy backend available\")",
		"",
		"type BackendNode struct {",
		"\tID          string",
		"\tEndpoint    string",
		"\tWeight      int",
		"\tHealthy     bool",
		"\tLastChecked time.Time",
		"}",
		"",
		"type FailoverRouter struct {",
		"\tmu       sync.RWMutex",
		"\tnodes    []BackendNode",
		"\tcursor   int",
		"\tattempts int",
		"}",
		"",
		"func NewFailoverRouter(nodes []BackendNode) *FailoverRouter {",
		"\tcp := make([]BackendNode, len(nodes))",
		"\tcopy(cp, nodes)",
		"\treturn &FailoverRouter{nodes: cp}",
		"}",
	}
	for i := 0; i < 42; i++ {
		lines = append(lines, fmt.Sprintf("func (r *FailoverRouter) EvaluateRule%02d(ctx context.Context, tenant string) bool {", i))
		lines = append(lines, fmt.Sprintf("\t// Rule %02d validates tenant=%s failover eligibility with zero lock contention", i, "tenant"))
		if i == 10 && version == 2 {
			lines = append(lines, "\treturn ctx.Err() == nil && len(tenant) > 1 // v2 guard tightened")
		} else if i == 10 && version >= 3 {
			lines = append(lines, "\treturn ctx.Err() == nil && len(tenant) > 2 // v3 guard verified")
		} else {
			lines = append(lines, "\treturn ctx.Err() == nil && len(tenant) > 0")
		}
		lines = append(lines, "}")
	}
	for idx, ln := range lines {
		fmt.Fprintf(&b, "%4d→%s\n", idx+1, ln)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func crossProtoShellTestLogFixture(passFinal bool) string {
	var b strings.Builder
	b.WriteString("\x1b[36m$ go test -v ./internal/router/...\x1b[0m\n")
	for i := 0; i < 58; i++ {
		fmt.Fprintf(&b, "=== RUN   TestRouterCandidateCheck_%02d\n--- PASS: TestRouterCandidateCheck_%02d (0.01s)\n", i, i)
	}
	if !passFinal {
		b.WriteString("=== RUN   TestRouterFailoverBudget\n")
		b.WriteString("    router_test.go:142: expected failover attempt 1 to hit fallback, got status 503\n")
		b.WriteString("--- FAIL: TestRouterFailoverBudget (0.02s)\n")
		b.WriteString("FAIL\tgithub.com/acme/router/internal/router\t0.812s\n")
	} else {
		b.WriteString("=== RUN   TestRouterFailoverBudget\n")
		b.WriteString("--- PASS: TestRouterFailoverBudget (0.01s)\n")
		b.WriteString("ok  \tgithub.com/acme/router/internal/router\t0.641s\n")
	}
	return b.String()
}

func TestRealBinaryCrossProtocolCodingAgentReplay(t *testing.T) {
	babelBin := resolveOrBuildBabelBinaryForTest(t)
	t.Setenv("BABEL_TEST_BINARY", babelBin)

	const role2CompilerSecret = "sk-ROLE2-COMPILER-SECRET-NEVER-LEAK"

	root := t.TempDir()
	compilerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes))
		body, _ := DecodeRecord(raw)
		msgs := array(body["messages"])
		answer := "ok"
		if len(msgs) >= 2 {
			sysMsg := textValue(object(msgs[0])["content"])
			if strings.Contains(sysMsg, "语义对照审阅器") {
				answer = `{"pass":true,"missing":[]}`
			} else if inRec, err := DecodeRecord([]byte(textValue(object(msgs[1])["content"]))); err == nil {
				answer = compactMockCompilerText(textValue(inRec["original"]))
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Record{
			"choices": []Record{{"finish_reason": "stop", "message": Record{"content": answer}}},
			"usage":   Record{"prompt_tokens": 60, "completion_tokens": 20},
		})
	}))
	defer compilerSrv.Close()

	type capturedUpstreamReq struct {
		Path    string
		Query   string
		Headers http.Header
		RawBody []byte
		Doc     Record
	}

	var (
		forceOpenAIPrimary503 atomic.Bool
		openaiPrimaryHits     atomic.Int32
		openaiFallbackHits    atomic.Int32
		anthropicUpHits       atomic.Int32
		geminiUpHits          atomic.Int32
		secretLeakMu          sync.Mutex
		secretLeakErrors      []string

		capMu             sync.Mutex
		openaiPrimaryReqs []capturedUpstreamReq
		openaiFallbackReq []capturedUpstreamReq
		anthropicUpReqs   []capturedUpstreamReq
		geminiUpReqs      []capturedUpstreamReq
	)

	checkNoCompilerSecretLeak := func(serverName string, r *http.Request) {
		for _, hdr := range []string{"Authorization", "x-api-key", "x-goog-api-key", "api-key"} {
			if strings.Contains(r.Header.Get(hdr), role2CompilerSecret) {
				secretLeakMu.Lock()
				secretLeakErrors = append(secretLeakErrors, fmt.Sprintf("%s received Role-2 compiler key in %s", serverName, hdr))
				secretLeakMu.Unlock()
			}
		}
	}

	// 1. Mock OpenAI Chat SSE upstream (Primary for Anthropic->OpenAI and Gemini->OpenAI).
	openaiPrimarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openaiPrimaryHits.Add(1)
		checkNoCompilerSecretLeak("openaiPrimary", r)
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
		doc, _ := DecodeRecord(raw)

		capMu.Lock()
		openaiPrimaryReqs = append(openaiPrimaryReqs, capturedUpstreamReq{
			Path:    r.URL.Path,
			Query:   r.URL.RawQuery,
			Headers: r.Header.Clone(),
			RawBody: raw,
			Doc:     doc,
		})
		capMu.Unlock()

		if forceOpenAIPrimary503.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"primary openai cluster overloaded","type":"server_error"}}`)
			return
		}

		model := textValue(doc["model"])
		msgs := array(doc["messages"])
		toolMsgCount := 0
		for _, m := range msgs {
			if textValue(object(m)["role"]) == "tool" {
				toolMsgCount++
			}
		}

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		writeChunks := func(chunks []string) {
			for _, c := range chunks {
				_, _ = io.WriteString(w, c+"\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
		}

		if model == "gpt-4o-gemini-bridge" {
			// Scenario 3: Gemini CLI -> OpenAI Chat SSE (3 turns)
			switch toolMsgCount {
			case 0:
				writeChunks([]string{
					`data: {"id":"chatcmpl-g1","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Checking engine.go for Gemini CLI."},"finish_reason":null}]}`,
					`data: {"id":"chatcmpl-g1","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{"content":"Reading internal/router/engine.go"},"finish_reason":null}]}`,
					`data: {"id":"chatcmpl-g1","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_gem_1","type":"function","function":{"name":"read_file","arguments":""}}]},"finish_reason":null}]}`,
					`data: {"id":"chatcmpl-g1","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"internal/router/engine.go\"}"}}]},"finish_reason":null}]}`,
					`data: {"id":"chatcmpl-g1","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
					`data: {"id":"chatcmpl-g1","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[],"usage":{"prompt_tokens":340,"completion_tokens":26,"total_tokens":366,"prompt_tokens_details":{"cached_tokens":80}}}`,
					`data: [DONE]`,
				})
			case 1:
				writeChunks([]string{
					`data: {"id":"chatcmpl-g2","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{"role":"assistant","content":"Re-reading updated file"},"finish_reason":null}]}`,
					`data: {"id":"chatcmpl-g2","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_gem_2","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"internal/router/engine.go\"}"}}]},"finish_reason":null}]}`,
					`data: {"id":"chatcmpl-g2","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
					`data: {"id":"chatcmpl-g2","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[],"usage":{"prompt_tokens":620,"completion_tokens":24,"total_tokens":644,"prompt_tokens_details":{"cached_tokens":160}}}`,
					`data: [DONE]`,
				})
			default:
				writeChunks([]string{
					`data: {"id":"chatcmpl-g3","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Both snapshots verified."},"finish_reason":null}]}`,
					`data: {"id":"chatcmpl-g3","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{"content":"Gemini bridge audit complete: EvaluateRule10 tightened safely."},"finish_reason":null}]}`,
					`data: {"id":"chatcmpl-g3","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
					`data: {"id":"chatcmpl-g3","object":"chat.completion.chunk","model":"gpt-4o-gemini-bridge","choices":[],"usage":{"prompt_tokens":790,"completion_tokens":42,"total_tokens":832,"prompt_tokens_details":{"cached_tokens":210}}}`,
					`data: [DONE]`,
				})
			}
			return
		}

		// Scenario 1: Claude Code -> OpenAI Chat SSE (Turns 1, 2, 4; Turn 3 fails over to fallback)
		switch toolMsgCount {
		case 0:
			writeChunks([]string{
				`data: {"id":"chatcmpl-cc1","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Inspecting FailoverRouter first."},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc1","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"content":"Let me read internal/router/engine.go."},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc1","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_cc_read_1","type":"function","function":{"name":"Read","arguments":""}}]},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc1","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"file_path\":\"internal/router/engine.go\","}}]},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc1","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"offset\":1,\"limit\":220}"}}]},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc1","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`data: {"id":"chatcmpl-cc1","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[],"usage":{"prompt_tokens":420,"completion_tokens":34,"total_tokens":454,"prompt_tokens_details":{"cached_tokens":120}}}`,
				`data: [DONE]`,
			})
		case 1:
			writeChunks([]string{
				`data: {"id":"chatcmpl-cc2","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Re-reading after first edit."},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc2","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"content":"Checking updated engine.go."},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc2","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_cc_read_2","type":"function","function":{"name":"Read","arguments":""}}]},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc2","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"file_path\":\"internal/router/engine.go\",\"offset\":1,\"limit\":220}"}}]},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc2","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`data: {"id":"chatcmpl-cc2","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[],"usage":{"prompt_tokens":960,"completion_tokens":36,"total_tokens":996,"prompt_tokens_details":{"cached_tokens":300}}}`,
				`data: [DONE]`,
			})
		default:
			writeChunks([]string{
				`data: {"id":"chatcmpl-cc4","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"All 3 reads confirm v3 guard."},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc4","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{"content":"Fix confirmed: EvaluateRule10 enforces len(tenant) > 2 without data races."},"finish_reason":null}]}`,
				`data: {"id":"chatcmpl-cc4","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
				`data: {"id":"chatcmpl-cc4","object":"chat.completion.chunk","model":"gpt-4o-claude-bridge","choices":[],"usage":{"prompt_tokens":1320,"completion_tokens":48,"total_tokens":1368,"prompt_tokens_details":{"cached_tokens":520}}}`,
				`data: [DONE]`,
			})
		}
	}))
	defer openaiPrimarySrv.Close()

	// 2. Mock OpenAI Chat SSE fallback upstream (handles Turn 3 after primary 503 failover).
	openaiFallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		openaiFallbackHits.Add(1)
		checkNoCompilerSecretLeak("openaiFallback", r)
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
		doc, _ := DecodeRecord(raw)

		capMu.Lock()
		openaiFallbackReq = append(openaiFallbackReq, capturedUpstreamReq{
			Path:    r.URL.Path,
			Query:   r.URL.RawQuery,
			Headers: r.Header.Clone(),
			RawBody: raw,
			Doc:     doc,
		})
		capMu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"id":"chatcmpl-cc3-fb","object":"chat.completion.chunk","model":"gpt-4o-claude-fallback","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Recovered on fallback cluster."},"finish_reason":null}]}`,
			`data: {"id":"chatcmpl-cc3-fb","object":"chat.completion.chunk","model":"gpt-4o-claude-fallback","choices":[{"index":0,"delta":{"content":"Failover active; verifying final revision."},"finish_reason":null}]}`,
			`data: {"id":"chatcmpl-cc3-fb","object":"chat.completion.chunk","model":"gpt-4o-claude-fallback","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_cc_read_3","type":"function","function":{"name":"Read","arguments":""}}]},"finish_reason":null}]}`,
			`data: {"id":"chatcmpl-cc3-fb","object":"chat.completion.chunk","model":"gpt-4o-claude-fallback","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"file_path\":\"internal/router/engine.go\","}}]},"finish_reason":null}]}`,
			`data: {"id":"chatcmpl-cc3-fb","object":"chat.completion.chunk","model":"gpt-4o-claude-fallback","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"offset\":1,\"limit\":220}"}}]},"finish_reason":null}]}`,
			`data: {"id":"chatcmpl-cc3-fb","object":"chat.completion.chunk","model":"gpt-4o-claude-fallback","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			`data: {"id":"chatcmpl-cc3-fb","object":"chat.completion.chunk","model":"gpt-4o-claude-fallback","choices":[],"usage":{"prompt_tokens":1180,"completion_tokens":40,"total_tokens":1220,"prompt_tokens_details":{"cached_tokens":410}}}`,
			`data: [DONE]`,
		}
		for _, c := range chunks {
			_, _ = io.WriteString(w, c+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer openaiFallbackSrv.Close()

	// 3. Mock Anthropic Messages SSE upstream (for Codex Responses -> Anthropic SSE).
	anthropicUpstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anthropicUpHits.Add(1)
		checkNoCompilerSecretLeak("anthropicUpstream", r)
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
		doc, _ := DecodeRecord(raw)

		capMu.Lock()
		anthropicUpReqs = append(anthropicUpReqs, capturedUpstreamReq{
			Path:    r.URL.Path,
			Query:   r.URL.RawQuery,
			Headers: r.Header.Clone(),
			RawBody: raw,
			Doc:     doc,
		})
		capMu.Unlock()

		toolResults := 0
		for _, m := range array(doc["messages"]) {
			for _, p := range array(object(m)["content"]) {
				if textValue(object(p)["type"]) == "tool_result" {
					toolResults++
				}
			}
		}

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		writeSSE := func(events []string) {
			for _, ev := range events {
				_, _ = io.WriteString(w, ev+"\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
		}

		switch toolResults {
		case 0:
			writeSSE([]string{
				`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_cx_a1","model":"claude-sonnet-4-20250514","usage":{"input_tokens":220,"cache_read_input_tokens":90,"output_tokens":0}}}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Running router tests via Anthropic."}}`,
				`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_cx_a1","name":"shell","input":{}}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"go test ./internal/router/...\"}"}}`,
				`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":1}`,
				`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":28}}`,
				`event: message_stop` + "\n" + `data: {"type":"message_stop"}`,
			})
		case 1:
			writeSSE([]string{
				`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_cx_a2","model":"claude-sonnet-4-20250514","usage":{"input_tokens":480,"cache_read_input_tokens":200,"output_tokens":0}}}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Re-running suite after fix."}}`,
				`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_cx_a2","name":"shell","input":{}}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"go test ./internal/router/...\"}"}}`,
				`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":1}`,
				`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":30}}`,
				`event: message_stop` + "\n" + `data: {"type":"message_stop"}`,
			})
		default:
			writeSSE([]string{
				`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_cx_a3","model":"claude-sonnet-4-20250514","usage":{"input_tokens":500,"cache_read_input_tokens":240,"output_tokens":0}}}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"All router tests now pass cleanly on Anthropic upstream."}}`,
				`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}`,
				`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":35}}`,
				`event: message_stop` + "\n" + `data: {"type":"message_stop"}`,
			})
		}
	}))
	defer anthropicUpstreamSrv.Close()

	// 4. Mock Gemini :streamGenerateContent?alt=sse upstream (for Codex Responses -> Gemini SSE).
	geminiUpstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		geminiUpHits.Add(1)
		checkNoCompilerSecretLeak("geminiUpstream", r)
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
		doc, _ := DecodeRecord(raw)

		capMu.Lock()
		geminiUpReqs = append(geminiUpReqs, capturedUpstreamReq{
			Path:    r.URL.Path,
			Query:   r.URL.RawQuery,
			Headers: r.Header.Clone(),
			RawBody: raw,
			Doc:     doc,
		})
		capMu.Unlock()

		funcRespCount := 0
		for _, c := range array(doc["contents"]) {
			for _, p := range array(object(c)["parts"]) {
				if object(p)["functionResponse"] != nil {
					funcRespCount++
				}
			}
		}

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		writeSSE := func(chunks []string) {
			for _, c := range chunks {
				_, _ = io.WriteString(w, c+"\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
		}

		switch funcRespCount {
		case 0:
			writeSSE([]string{
				`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Running router tests via Gemini."}]}}]}`,
				`data: {"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"id":"call_cx_g1","name":"shell","args":{"command":"go test ./internal/router/..."}}}]}}],"usageMetadata":{"promptTokenCount":290,"candidatesTokenCount":24,"totalTokenCount":314,"cachedContentTokenCount":70}}`,
			})
		case 1:
			writeSSE([]string{
				`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Re-checking router suite on Gemini."}]}}]}`,
				`data: {"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"functionCall":{"id":"call_cx_g2","name":"shell","args":{"command":"go test ./internal/router/..."}}}]}}],"usageMetadata":{"promptTokenCount":610,"candidatesTokenCount":26,"totalTokenCount":636,"cachedContentTokenCount":180}}`,
			})
		default:
			writeSSE([]string{
				`data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"All router tests pass via Gemini SSE bridge."}]}}]}`,
				`data: {"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[]}}],"usageMetadata":{"promptTokenCount":660,"candidatesTokenCount":32,"totalTokenCount":692,"cachedContentTokenCount":210}}`,
			})
		}
	}))
	defer geminiUpstreamSrv.Close()

	profiles := Record{
		"crossproto": Record{
			"base_url":                   compilerSrv.URL,
			"api_key":                    role2CompilerSecret,
			"model":                      "mock-compiler-flash",
			"token_encoding":             "o200k_base",
			"strategy_preset":            "balanced",
			"compiler_input_usd_per_1m":  0.25,
			"compiler_output_usd_per_1m": 1.0,
			"consumer_input_usd_per_1m":  3.0,
			"cache_read_discount":        0.9,
			"upstream_routes": []Record{
				{
					"id":            "claude-to-openai-ha",
					"name":          "Claude-to-OpenAI-HA",
					"protocol":      "anthropic",
					"model_pattern": "claude-cross-*",
					"primary": Record{
						"url":             openaiPrimarySrv.URL + "/v1",
						"api_key":         "sk-primary-openai-route-key",
						"model_rewrite":   "gpt-4o-claude-bridge",
						"target_protocol": "openai",
					},
					"fallbacks": []Record{
						{
							"url":             openaiFallbackSrv.URL + "/v1",
							"api_key":         "sk-fb-openai-route-key",
							"model_rewrite":   "gpt-4o-claude-fallback",
							"target_protocol": "openai",
						},
					},
					"enabled": true,
				},
				{
					"id":            "codex-to-anthropic",
					"name":          "Codex-to-Anthropic",
					"protocol":      "responses",
					"model_pattern": "codex-anth-*",
					"primary": Record{
						"url":             anthropicUpstreamSrv.URL,
						"api_key":         "sk-route-anthropic-key",
						"model_rewrite":   "claude-sonnet-4-20250514",
						"target_protocol": "anthropic",
					},
					"enabled": true,
				},
				{
					"id":            "codex-to-gemini",
					"name":          "Codex-to-Gemini",
					"protocol":      "responses",
					"model_pattern": "codex-gem-*",
					"primary": Record{
						"url":             geminiUpstreamSrv.URL,
						"api_key":         "AIza-route-gemini-key",
						"model_rewrite":   "gemini-2.5-pro",
						"target_protocol": "gemini",
					},
					"enabled": true,
				},
				{
					"id":            "gemini-to-openai",
					"name":          "Gemini-to-OpenAI",
					"protocol":      "gemini",
					"model_pattern": "gemini-cross-*",
					"primary": Record{
						"url":             openaiPrimarySrv.URL + "/v1",
						"api_key":         "sk-route-gem2oa-key",
						"model_rewrite":   "gpt-4o-gemini-bridge",
						"target_protocol": "openai",
					},
					"enabled": true,
				},
			},
		},
	}

	endpoint := startBabelServerProcess(t, root, profiles, "crossproto")
	client := &http.Client{Timeout: 20 * time.Second}

	postJSON := func(path string, headers map[string]string, payload Record) (int, http.Header, []byte) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, endpoint+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST %s failed: %v", path, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		if err != nil {
			t.Fatalf("read POST %s response: %v", path, err)
		}
		return resp.StatusCode, resp.Header.Clone(), body
	}

	fetchJSON := func(path string) Record {
		t.Helper()
		resp, err := client.Get(endpoint + path)
		if err != nil {
			t.Fatalf("GET %s failed: %v", path, err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		if err != nil {
			t.Fatalf("read GET %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, resp.StatusCode, string(raw))
		}
		rec, err := DecodeRecord(raw)
		if err != nil {
			t.Fatalf("decode GET %s JSON: %v", path, err)
		}
		return rec
	}

	// =========================================================================
	// Scenario 1: Claude Code (Anthropic /v1/messages SSE) -> OpenAI Chat SSE
	// + Turn 3 HTTP 503 Pre-First-Byte Failover + Compression + Prefix Guard
	// =========================================================================
	t.Run("ClaudeCode_AnthropicToOpenAI_Failover503_Compression", func(t *testing.T) {
		beforeHealth := fetchJSON("/healthz")
		beforeMetrics := object(beforeHealth["metrics"])
		beforePromptTok, _ := integer(beforeMetrics["upstream_prompt_tokens_total"])
		beforeCachedTok, _ := integer(beforeMetrics["upstream_cached_tokens_total"])

		// Include decorative separators & verbose wording inside cache_control system[0]
		// to prove Babel keeps the cached prefix 100% byte-identical across all 4 turns.
		const stableSystemPrompt = "================================================================\n\n\n\n" +
			"You are Claude Code auditing a production Go failover router repository.   \n" +
			"Before editing any public function signature, interface, or configuration file, you must carefully inspect all existing callers, related unit tests, and downstream caller contracts across every package.\n" +
			"----------------------------------------------------------------\n" +
			"Always preserve idempotency keys and never bypass cache_control prefix immutability."

		tools := []any{
			Record{
				"name":        "Read",
				"description": "Read a source file from the workspace by path and optional line range.",
				"input_schema": Record{
					"type": "object",
					"properties": Record{
						"file_path": Record{"type": "string", "title": "File Path"},
						"offset":    Record{"type": "integer", "title": "Offset"},
						"limit":     Record{"type": "integer", "title": "Limit"},
					},
					"required": []any{"file_path"},
				},
			},
			Record{
				"name":        "Edit",
				"description": "Apply a targeted text replacement inside a workspace source file.",
				"input_schema": Record{
					"type": "object",
					"properties": Record{
						"file_path":  Record{"type": "string"},
						"old_string": Record{"type": "string"},
						"new_string": Record{"type": "string"},
					},
					"required": []any{"file_path", "old_string", "new_string"},
				},
			},
		}

		anthHeaders := map[string]string{
			"x-api-key":                   "sk-client-claude-code-key",
			"anthropic-version":           "2023-06-01",
			"X-Babel-Tool-Result-Distill": "aggressive",
		}
		fileV1 := crossProtoGoSourceFixture(1)
		fileV2 := crossProtoGoSourceFixture(2)
		fileV3 := crossProtoGoSourceFixture(3)

		messages := []any{
			Record{"role": "user", "content": "Inspect internal/router/engine.go and tighten EvaluateRule10."},
		}

		sendClaudeTurn := func(turn int, force503 bool) (http.Header, parsedAnthropicStream) {
			t.Helper()
			if force503 {
				forceOpenAIPrimary503.Store(true)
				defer forceOpenAIPrimary503.Store(false)
			}
			payload := Record{
				"model":      "claude-cross-sonnet-4",
				"max_tokens": 1024,
				"stream":     true,
				"system": []any{
					Record{
						"type":          "text",
						"text":          stableSystemPrompt,
						"cache_control": Record{"type": "ephemeral"},
					},
				},
				"tools":    tools,
				"messages": messages,
			}
			status, hdr, body := postJSON("/v1/messages", anthHeaders, payload)
			if status != http.StatusOK {
				t.Fatalf("Claude turn %d status=%d body=%s", turn, status, string(body))
			}
			if got := hdr.Get("X-Babel-Translated-Protocol"); got != "anthropic->openai" {
				t.Fatalf("Claude turn %d X-Babel-Translated-Protocol=%q; want anthropic->openai", turn, got)
			}
			if got := hdr.Get("X-Babel-Upstream-Route"); got != "Claude-to-OpenAI-HA" {
				t.Fatalf("Claude turn %d X-Babel-Upstream-Route=%q; want Claude-to-OpenAI-HA", turn, got)
			}
			parsed := verifyAndParseAnthropicSSE(t, body)
			return hdr, parsed
		}

		// Turn 1: initial Read tool_use
		hdr1, p1 := sendClaudeTurn(1, false)
		if hdr1.Get("X-Babel-Upstream-Failovers") != "" {
			t.Fatalf("Claude turn 1 unexpected failover header %q", hdr1.Get("X-Babel-Upstream-Failovers"))
		}
		if p1.StopReason != "tool_use" || len(p1.ToolUses) != 1 {
			t.Fatalf("Claude turn 1 expected 1 tool_use (stop_reason=tool_use), got stop=%q tools=%+v", p1.StopReason, p1.ToolUses)
		}
		if p1.ToolUses[0].ID != "call_cc_read_1" || p1.ToolUses[0].Name != "Read" ||
			textValue(p1.ToolUses[0].Input["file_path"]) != "internal/router/engine.go" {
			t.Fatalf("Claude turn 1 tool_use mismatch: %+v", p1.ToolUses[0])
		}
		if v, _ := integer(p1.ToolUses[0].Input["offset"]); v != 1 {
			t.Fatalf("Claude turn 1 tool_use offset=%v; want 1", p1.ToolUses[0].Input["offset"])
		}
		if v, _ := integer(p1.ToolUses[0].Input["limit"]); v != 220 {
			t.Fatalf("Claude turn 1 tool_use limit=%v; want 220", p1.ToolUses[0].Input["limit"])
		}
		if !strings.Contains(p1.Thinking, "FailoverRouter") || !strings.Contains(p1.Text, "engine.go") {
			t.Fatalf("Claude turn 1 missing thinking/text: thinking=%q text=%q", p1.Thinking, p1.Text)
		}

		// Turn 2: return fileV1, receive call_cc_read_2
		messages = append(messages,
			Record{
				"role": "assistant",
				"content": []any{
					Record{"type": "text", "text": p1.Text},
					Record{"type": "tool_use", "id": p1.ToolUses[0].ID, "name": p1.ToolUses[0].Name, "input": p1.ToolUses[0].Input},
				},
			},
			Record{
				"role": "user",
				"content": []any{
					Record{"type": "tool_result", "tool_use_id": p1.ToolUses[0].ID, "content": fileV1},
				},
			},
		)
		_, p2 := sendClaudeTurn(2, false)
		if p2.StopReason != "tool_use" || len(p2.ToolUses) != 1 || p2.ToolUses[0].ID != "call_cc_read_2" || p2.ToolUses[0].Name != "Read" {
			t.Fatalf("Claude turn 2 unexpected tool_use: stop=%q tools=%+v", p2.StopReason, p2.ToolUses)
		}

		// Turn 3: return fileV2, FORCE PRIMARY HTTP 503 -> PRE-FIRST-BYTE FAILOVER TO FALLBACK!
		messages = append(messages,
			Record{
				"role": "assistant",
				"content": []any{
					Record{"type": "text", "text": p2.Text},
					Record{"type": "tool_use", "id": p2.ToolUses[0].ID, "name": p2.ToolUses[0].Name, "input": p2.ToolUses[0].Input},
				},
			},
			Record{
				"role": "user",
				"content": []any{
					Record{"type": "tool_result", "tool_use_id": p2.ToolUses[0].ID, "content": fileV2},
				},
			},
		)
		primaryBeforeT3 := openaiPrimaryHits.Load()
		fallbackBeforeT3 := openaiFallbackHits.Load()
		hdr3, p3 := sendClaudeTurn(3, true)
		if got := hdr3.Get("X-Babel-Upstream-Failovers"); got != "1" {
			t.Fatalf("Claude turn 3 expected X-Babel-Upstream-Failovers=1, got %q", got)
		}
		if openaiPrimaryHits.Load() != primaryBeforeT3+1 || openaiFallbackHits.Load() != fallbackBeforeT3+1 {
			t.Fatalf("Claude turn 3 expected +1 primary and +1 fallback hit, got primary=%d->%d fallback=%d->%d",
				primaryBeforeT3, openaiPrimaryHits.Load(), fallbackBeforeT3, openaiFallbackHits.Load())
		}
		if p3.StopReason != "tool_use" || len(p3.ToolUses) != 1 || p3.ToolUses[0].ID != "call_cc_read_3" || p3.ToolUses[0].Name != "Read" {
			t.Fatalf("Claude turn 3 failover tool_use mismatch: stop=%q tools=%+v", p3.StopReason, p3.ToolUses)
		}
		if textValue(p3.ToolUses[0].Input["file_path"]) != "internal/router/engine.go" {
			t.Fatalf("Claude turn 3 failover tool_use input mismatch: %+v", p3.ToolUses[0].Input)
		}

		// Turn 4: return fileV3 + final user question -> verify compression + cache_control prefix integrity!
		messages = append(messages,
			Record{
				"role": "assistant",
				"content": []any{
					Record{"type": "text", "text": p3.Text},
					Record{"type": "tool_use", "id": p3.ToolUses[0].ID, "name": p3.ToolUses[0].Name, "input": p3.ToolUses[0].Input},
				},
			},
			Record{
				"role": "user",
				"content": []any{
					Record{"type": "tool_result", "tool_use_id": p3.ToolUses[0].ID, "content": fileV3},
					Record{"type": "text", "text": "Confirm EvaluateRule10 fix and summarize findings."},
				},
			},
		)
		hdr4, p4 := sendClaudeTurn(4, false)
		if p4.StopReason != "end_turn" || !strings.Contains(p4.Text, "EvaluateRule10") {
			t.Fatalf("Claude turn 4 unexpected final response: stop=%q text=%q", p4.StopReason, p4.Text)
		}
		if status := hdr4.Get("X-Babel-Status"); status != "adopted" {
			t.Fatalf("Claude turn 4 expected X-Babel-Status=adopted on repeated file reads, got %q", status)
		}
		savedT4, err := strconv.Atoi(strings.TrimSpace(hdr4.Get("X-Babel-Saved-Tokens")))
		if err != nil || savedT4 <= 0 {
			t.Fatalf("Claude turn 4 expected positive X-Babel-Saved-Tokens, got %q (err=%v)", hdr4.Get("X-Babel-Saved-Tokens"), err)
		}

		// Inspect captured OpenAI requests across all 4 turns:
		// - Verify fallback auth isolation & model rewrite on Turn 3
		// - Verify cache_control system prompt was NOT modified on any turn
		// - Verify Turn 4 compressed earlier repeated file reads (smaller forwarded bytes!)
		capMu.Lock()
		if len(openaiFallbackReq) != 1 {
			capMu.Unlock()
			t.Fatalf("expected 1 fallback OpenAI capture, got %d", len(openaiFallbackReq))
		}
		fbCap := openaiFallbackReq[0]
		allClaudeOpenAICaps := append([]capturedUpstreamReq{}, openaiPrimaryReqs...)
		allClaudeOpenAICaps = append(allClaudeOpenAICaps, fbCap)
		t4Cap := openaiPrimaryReqs[len(openaiPrimaryReqs)-1]
		capMu.Unlock()

		if fbCap.Headers.Get("Authorization") != "Bearer sk-fb-openai-route-key" || fbCap.Headers.Get("x-api-key") != "" {
			t.Fatalf("Turn 3 fallback auth header mismatch: Authorization=%q x-api-key=%q",
				fbCap.Headers.Get("Authorization"), fbCap.Headers.Get("x-api-key"))
		}
		if textValue(fbCap.Doc["model"]) != "gpt-4o-claude-fallback" {
			t.Fatalf("Turn 3 fallback model=%q; want gpt-4o-claude-fallback", textValue(fbCap.Doc["model"]))
		}

		for idx, c := range allClaudeOpenAICaps {
			oaMsgs := array(c.Doc["messages"])
			if len(oaMsgs) == 0 {
				t.Fatalf("Claude OpenAI capture %d missing messages", idx)
			}
			sysMsg := object(oaMsgs[0])
			if textValue(sysMsg["role"]) != "system" || textValue(sysMsg["content"]) != stableSystemPrompt {
				t.Fatalf("Claude OpenAI capture %d mutated cache_control system prefix!\ngot =%q\nwant=%q",
					idx, textValue(sysMsg["content"]), stableSystemPrompt)
			}
		}

		// Compare Turn 4 forwarded tool message bytes vs raw 3x file reads.
		var fwdTool1, fwdTool2, fwdTool3 string
		for _, m := range array(t4Cap.Doc["messages"]) {
			mm := object(m)
			if textValue(mm["role"]) != "tool" {
				continue
			}
			switch textValue(mm["tool_call_id"]) {
			case "call_cc_read_1":
				fwdTool1 = textValue(mm["content"])
			case "call_cc_read_2":
				fwdTool2 = textValue(mm["content"])
			case "call_cc_read_3":
				fwdTool3 = textValue(mm["content"])
			}
		}
		origToolBytes := len(fileV1) + len(fileV2) + len(fileV3)
		fwdToolBytes := len(fwdTool1) + len(fwdTool2) + len(fwdTool3)
		if fwdToolBytes >= origToolBytes {
			t.Fatalf("Claude turn 4 failed to reduce forwarded tool bytes across repeated reads: orig=%d fwd=%d", origToolBytes, fwdToolBytes)
		}
		if fwdTool3 != fileV3 {
			t.Fatalf("Claude turn 4 most recent file read call_cc_read_3 should remain verbatim")
		}
		t.Logf("scenario1_claude_to_openai: turn4_saved_tokens=%d orig_tool_bytes=%d fwd_tool_bytes=%d reduction_pct=%.2f%%",
			savedT4, origToolBytes, fwdToolBytes, float64(origToolBytes-fwdToolBytes)/float64(origToolBytes)*100)

		// Verify /healthz & /api/logs recorded exact upstream prompt/cached usage, failover, and translated protocol.
		afterHealth := fetchJSON("/healthz")
		afterMetrics := object(afterHealth["metrics"])
		gotPromptDelta, _ := integer(afterMetrics["upstream_prompt_tokens_total"])
		gotCachedDelta, _ := integer(afterMetrics["upstream_cached_tokens_total"])
		const wantPromptDelta = 420 + 960 + 1180 + 1320
		const wantCachedDelta = 120 + 300 + 410 + 520
		if gotPromptDelta-beforePromptTok != wantPromptDelta {
			t.Fatalf("/healthz upstream_prompt_tokens_total delta=%d; want %d", gotPromptDelta-beforePromptTok, wantPromptDelta)
		}
		if gotCachedDelta-beforeCachedTok != wantCachedDelta {
			t.Fatalf("/healthz upstream_cached_tokens_total delta=%d; want %d", gotCachedDelta-beforeCachedTok, wantCachedDelta)
		}
		if prot, _ := integer(afterMetrics["cache_prefix_protected_total"]); prot <= 0 {
			t.Fatalf("/healthz expected cache_prefix_protected_total > 0, got %d", prot)
		}

		logsDoc := fetchJSON("/api/logs")
		foundFailoverLog := false
		foundFinalUsageLog := false
		for _, item := range array(logsDoc["logs"]) {
			lm := object(item)
			if textValue(lm["translated_protocol"]) != "anthropic->openai" {
				continue
			}
			rp, _ := integer(lm["real_prompt_tokens"])
			rc, _ := integer(lm["upstream_cached_tokens"])
			fo, _ := integer(lm["upstream_failovers"])
			if fo == 1 && rp == 1180 && rc == 410 {
				foundFailoverLog = true
			}
			if rp == 1320 && rc == 520 {
				foundFinalUsageLog = true
			}
		}
		if !foundFailoverLog {
			t.Fatalf("/api/logs missing Turn 3 failover entry (translated_protocol=anthropic->openai, upstream_failovers=1, real_prompt_tokens=1180, upstream_cached_tokens=410)")
		}
		if !foundFinalUsageLog {
			t.Fatalf("/api/logs missing Turn 4 usage entry (translated_protocol=anthropic->openai, real_prompt_tokens=1320, upstream_cached_tokens=520)")
		}
	})

	// =========================================================================
	// Scenario 2: Codex (OpenAI /v1/responses SSE) -> Anthropic SSE & Gemini SSE
	// =========================================================================
	runCodexResponsesScenario := func(t *testing.T, model, wantTranslatedProto, wantCall1, wantCall2 string, wantFinalIn, wantFinalCached, wantFinalOut int64, getLastForwardedTool func() string) {
		t.Helper()
		failLog := crossProtoShellTestLogFixture(false)
		passLog := crossProtoShellTestLogFixture(true)
		respHeaders := map[string]string{
			"Authorization":               "Bearer sk-client-codex-key",
			"X-Babel-Tool-Result-Distill": "aggressive",
		}
		tools := []any{
			Record{
				"type":        "function",
				"name":        "shell",
				"description": "Execute a read-only diagnostic shell command in the workspace.",
				"parameters": Record{
					"type": "object",
					"properties": Record{
						"command": Record{"type": "string"},
					},
					"required": []any{"command"},
				},
			},
		}

		input := []any{
			Record{"type": "message", "role": "user", "content": "Run go test ./internal/router/... and fix any failure."},
		}

		sendTurn := func(turn int) (http.Header, parsedResponsesStream) {
			t.Helper()
			payload := Record{
				"model":        model,
				"instructions": "You are Codex CLI debugging router failover tests.",
				"stream":       true,
				"tools":        tools,
				"input":        input,
			}
			status, hdr, body := postJSON("/v1/responses", respHeaders, payload)
			if status != http.StatusOK {
				t.Fatalf("Codex %s turn %d status=%d body=%s", wantTranslatedProto, turn, status, string(body))
			}
			if got := hdr.Get("X-Babel-Translated-Protocol"); got != wantTranslatedProto {
				t.Fatalf("Codex %s turn %d X-Babel-Translated-Protocol=%q; want %q", wantTranslatedProto, turn, got, wantTranslatedProto)
			}
			return hdr, verifyAndParseResponsesSSE(t, body)
		}

		// Turn 1: expects text delta + function_call_arguments delta + response.completed output[]
		_, r1 := sendTurn(1)
		if r1.TextDeltas == "" {
			t.Fatalf("Codex %s turn 1 expected non-empty response.output_text.delta", wantTranslatedProto)
		}
		if gotArgs := r1.ToolArgDeltas[wantCall1]; !strings.Contains(gotArgs, "go test ./internal/router/...") {
			t.Fatalf("Codex %s turn 1 missing response.function_call_arguments.delta for %s: %+v", wantTranslatedProto, wantCall1, r1.ToolArgDeltas)
		}
		foundFC1 := false
		for _, item := range r1.CompletedOutput {
			if textValue(item["type"]) == "function_call" && textValue(item["call_id"]) == wantCall1 && textValue(item["name"]) == "shell" {
				foundFC1 = true
			}
		}
		if !foundFC1 {
			t.Fatalf("Codex %s turn 1 response.completed output missing function_call %s: %+v", wantTranslatedProto, wantCall1, r1.CompletedOutput)
		}

		// Turn 2: feed first failing shell output, expect second shell call
		input = append(input,
			Record{"type": "function_call", "call_id": wantCall1, "name": "shell", "arguments": `{"command":"go test ./internal/router/..."}`},
			Record{"type": "function_call_output", "call_id": wantCall1, "output": failLog},
		)
		_, r2 := sendTurn(2)
		if gotArgs := r2.ToolArgDeltas[wantCall2]; !strings.Contains(gotArgs, "go test ./internal/router/...") {
			t.Fatalf("Codex %s turn 2 missing function_call_arguments.delta for %s: %+v", wantTranslatedProto, wantCall2, r2.ToolArgDeltas)
		}

		// Turn 3: feed second passing shell output + user confirmation -> verify compression + final completed output & usage
		input = append(input,
			Record{"type": "function_call", "call_id": wantCall2, "name": "shell", "arguments": `{"command":"go test ./internal/router/..."}`},
			Record{"type": "function_call_output", "call_id": wantCall2, "output": passLog},
			Record{"type": "message", "role": "user", "content": "Confirm final test status."},
		)
		hdr3, r3 := sendTurn(3)
		if r3.TextDeltas == "" {
			t.Fatalf("Codex %s turn 3 expected final output_text.delta", wantTranslatedProto)
		}
		if len(r3.CompletedOutput) == 0 || textValue(r3.CompletedOutput[0]["type"]) != "message" {
			t.Fatalf("Codex %s turn 3 unexpected response.completed output: %+v", wantTranslatedProto, r3.CompletedOutput)
		}
		if inTok, _ := integer(r3.Usage["input_tokens"]); inTok != wantFinalIn {
			t.Fatalf("Codex %s turn 3 usage.input_tokens=%d; want %d (usage=%+v)", wantTranslatedProto, inTok, wantFinalIn, r3.Usage)
		}
		if outTok, _ := integer(r3.Usage["output_tokens"]); outTok != wantFinalOut {
			t.Fatalf("Codex %s turn 3 usage.output_tokens=%d; want %d (usage=%+v)", wantTranslatedProto, outTok, wantFinalOut, r3.Usage)
		}
		if details := object(r3.Usage["input_tokens_details"]); details != nil {
			if cachedTok, _ := integer(details["cached_tokens"]); cachedTok != wantFinalCached {
				t.Fatalf("Codex %s turn 3 usage.input_tokens_details.cached_tokens=%d; want %d", wantTranslatedProto, cachedTok, wantFinalCached)
			}
		} else {
			t.Fatalf("Codex %s turn 3 missing usage.input_tokens_details: %+v", wantTranslatedProto, r3.Usage)
		}

		savedT3, err := strconv.Atoi(strings.TrimSpace(hdr3.Get("X-Babel-Saved-Tokens")))
		if err != nil || savedT3 <= 0 {
			t.Fatalf("Codex %s turn 3 expected positive X-Babel-Saved-Tokens, got %q (err=%v)", wantTranslatedProto, hdr3.Get("X-Babel-Saved-Tokens"), err)
		}
		fwdFirstTool := getLastForwardedTool()
		if len(fwdFirstTool) >= len(failLog) {
			t.Fatalf("Codex %s turn 3 expected first shell output compressed before translation: orig=%d fwd=%d",
				wantTranslatedProto, len(failLog), len(fwdFirstTool))
		}
		t.Logf("scenario2_%s: turn3_saved_tokens=%d orig_shell_bytes=%d fwd_shell_bytes=%d",
			wantTranslatedProto, savedT3, len(failLog), len(fwdFirstTool))
	}

	t.Run("Codex_ResponsesToAnthropic_SSE", func(t *testing.T) {
		runCodexResponsesScenario(t, "codex-anth-1", "responses->anthropic", "call_cx_a1", "call_cx_a2", 740, 240, 35, func() string {
			capMu.Lock()
			defer capMu.Unlock()
			last := anthropicUpReqs[len(anthropicUpReqs)-1]
			if last.Headers.Get("x-api-key") != "sk-route-anthropic-key" || last.Headers.Get("anthropic-version") != "2023-06-01" {
				t.Errorf("unexpected Anthropic upstream headers: key=%q ver=%q", last.Headers.Get("x-api-key"), last.Headers.Get("anthropic-version"))
			}
			for _, m := range array(last.Doc["messages"]) {
				for _, p := range array(object(m)["content"]) {
					pm := object(p)
					if textValue(pm["type"]) == "tool_result" && textValue(pm["tool_use_id"]) == "call_cx_a1" {
						return textValue(pm["content"])
					}
				}
			}
			return ""
		})
	})

	t.Run("Codex_ResponsesToGemini_SSE", func(t *testing.T) {
		runCodexResponsesScenario(t, "codex-gem-1", "responses->gemini", "call_cx_g1", "call_cx_g2", 660, 210, 32, func() string {
			capMu.Lock()
			defer capMu.Unlock()
			last := geminiUpReqs[len(geminiUpReqs)-1]
			if !strings.HasSuffix(last.Path, ":streamGenerateContent") || last.Query != "alt=sse" {
				t.Errorf("unexpected Gemini SSE upstream target: path=%q query=%q", last.Path, last.Query)
			}
			if last.Headers.Get("x-goog-api-key") != "AIza-route-gemini-key" {
				t.Errorf("unexpected Gemini x-goog-api-key=%q", last.Headers.Get("x-goog-api-key"))
			}
			for _, c := range array(last.Doc["contents"]) {
				for _, p := range array(object(c)["parts"]) {
					if fr := object(object(p)["functionResponse"]); fr != nil {
						if resp := object(fr["response"]); resp != nil {
							if out := textValue(resp["output"]); out != "" {
								return out
							}
						}
					}
				}
			}
			return ""
		})
	})

	// =========================================================================
	// Scenario 3: Gemini CLI (:streamGenerateContent?alt=sse) -> OpenAI Chat SSE
	// =========================================================================
	t.Run("GeminiCLI_GeminiToOpenAI_SSE", func(t *testing.T) {
		fileV1 := crossProtoGoSourceFixture(1)
		fileV2 := crossProtoGoSourceFixture(2)
		gemPath := "/v1beta/models/gemini-cross-pro:streamGenerateContent?alt=sse"
		gemHeaders := map[string]string{
			"x-goog-api-key":              "AIza-client-gemini-cli-key",
			"X-Babel-Tool-Result-Distill": "aggressive",
		}
		tools := []any{
			Record{
				"functionDeclarations": []any{
					Record{
						"name":        "read_file",
						"description": "Read workspace source file contents.",
						"parameters": Record{
							"type": "OBJECT",
							"properties": Record{
								"path": Record{"type": "STRING"},
							},
							"required": []any{"path"},
						},
					},
				},
			},
		}
		contents := []any{
			Record{"role": "user", "parts": []any{Record{"text": "Audit internal/router/engine.go using read_file."}}},
		}

		sendGeminiTurn := func(turn int) (http.Header, parsedGeminiStream) {
			t.Helper()
			payload := Record{
				"systemInstruction": Record{
					"parts": []any{Record{"text": "You are Gemini CLI auditing Go failover routing."}},
				},
				"tools":    tools,
				"contents": contents,
			}
			status, hdr, body := postJSON(gemPath, gemHeaders, payload)
			if status != http.StatusOK {
				t.Fatalf("Gemini turn %d status=%d body=%s", turn, status, string(body))
			}
			if got := hdr.Get("X-Babel-Translated-Protocol"); got != "gemini->openai" {
				t.Fatalf("Gemini turn %d X-Babel-Translated-Protocol=%q; want gemini->openai", turn, got)
			}
			return hdr, verifyAndParseGeminiSSE(t, body)
		}

		// Turn 1: model emits thought + text + functionCall(read_file)
		_, g1 := sendGeminiTurn(1)
		if len(g1.FunctionCalls) != 1 || textValue(g1.FunctionCalls[0]["name"]) != "read_file" {
			t.Fatalf("Gemini turn 1 expected read_file functionCall, got %+v", g1.FunctionCalls)
		}
		if args := object(g1.FunctionCalls[0]["args"]); textValue(args["path"]) != "internal/router/engine.go" {
			t.Fatalf("Gemini turn 1 functionCall args mismatch: %+v", args)
		}

		// Turn 2: feed first functionResponse(fileV1), expect second read_file functionCall
		contents = append(contents,
			Record{"role": "model", "parts": []any{Record{"functionCall": g1.FunctionCalls[0]}}},
			Record{"role": "user", "parts": []any{Record{"functionResponse": Record{"id": "call_gem_1", "name": "read_file", "response": Record{"output": fileV1}}}}},
		)
		_, g2 := sendGeminiTurn(2)
		if len(g2.FunctionCalls) != 1 || textValue(g2.FunctionCalls[0]["name"]) != "read_file" {
			t.Fatalf("Gemini turn 2 expected second read_file functionCall, got %+v", g2.FunctionCalls)
		}

		// Turn 3: feed second functionResponse(fileV2) + user follow-up -> verify valid Gemini SSE + usageMetadata + compression
		contents = append(contents,
			Record{"role": "model", "parts": []any{Record{"functionCall": g2.FunctionCalls[0]}}},
			Record{"role": "user", "parts": []any{
				Record{"functionResponse": Record{"id": "call_gem_2", "name": "read_file", "response": Record{"output": fileV2}}},
				Record{"text": "Confirm both reads and conclude the audit."},
			}},
		)
		hdr3, g3 := sendGeminiTurn(3)
		if g3.FinishReason != "STOP" || !strings.Contains(g3.Text, "EvaluateRule10") {
			t.Fatalf("Gemini turn 3 unexpected completion: finish=%q text=%q", g3.FinishReason, g3.Text)
		}
		if pt, _ := integer(g3.UsageMetadata["promptTokenCount"]); pt != 790 {
			t.Fatalf("Gemini turn 3 usageMetadata.promptTokenCount=%d; want 790", pt)
		}
		if ct, _ := integer(g3.UsageMetadata["cachedContentTokenCount"]); ct != 210 {
			t.Fatalf("Gemini turn 3 usageMetadata.cachedContentTokenCount=%d; want 210", ct)
		}
		if outTok, _ := integer(g3.UsageMetadata["candidatesTokenCount"]); outTok != 42 {
			t.Fatalf("Gemini turn 3 usageMetadata.candidatesTokenCount=%d; want 42", outTok)
		}

		savedT3, err := strconv.Atoi(strings.TrimSpace(hdr3.Get("X-Babel-Saved-Tokens")))
		if err != nil || savedT3 <= 0 {
			t.Fatalf("Gemini turn 3 expected positive X-Babel-Saved-Tokens, got %q (err=%v)", hdr3.Get("X-Babel-Saved-Tokens"), err)
		}

		capMu.Lock()
		lastOA := openaiPrimaryReqs[len(openaiPrimaryReqs)-1]
		capMu.Unlock()
		if lastOA.Headers.Get("Authorization") != "Bearer sk-route-gem2oa-key" || lastOA.Headers.Get("x-goog-api-key") != "" {
			t.Fatalf("Gemini->OpenAI auth header mismatch: Authorization=%q x-goog-api-key=%q",
				lastOA.Headers.Get("Authorization"), lastOA.Headers.Get("x-goog-api-key"))
		}
		var firstToolBody string
		for _, m := range array(lastOA.Doc["messages"]) {
			mm := object(m)
			if textValue(mm["role"]) == "tool" && textValue(mm["tool_call_id"]) == "call_gem_1" {
				firstToolBody = textValue(mm["content"])
				break
			}
		}
		if firstToolBody == "" || len(firstToolBody) >= len(fileV1) {
			t.Fatalf("Gemini turn 3 expected compressed first read_file tool output: orig=%d fwd=%d", len(fileV1), len(firstToolBody))
		}
		t.Logf("scenario3_gemini_to_openai: turn3_saved_tokens=%d orig_file_bytes=%d fwd_file_bytes=%d",
			savedT3, len(fileV1), len(firstToolBody))
	})

	// =========================================================================
	// Scenario 4: Strict Fidelity Negative Controls (HTTP 400, ZERO Upstream Hits)
	// =========================================================================
	t.Run("StrictFidelityNegativeControls_HTTP400_ZeroUpstreamHits", func(t *testing.T) {
		beforeHits := openaiPrimaryHits.Load() + openaiFallbackHits.Load() + anthropicUpHits.Load() + geminiUpHits.Load()

		// 4a. Anthropic PDF document block -> HTTP 400
		pdfStatus, _, pdfBody := postJSON("/v1/messages", map[string]string{
			"x-api-key":         "sk-client-claude",
			"anthropic-version": "2023-06-01",
		}, Record{
			"model":      "claude-cross-sonnet-4",
			"max_tokens": 128,
			"stream":     true,
			"messages": []any{
				Record{
					"role": "user",
					"content": []any{
						Record{
							"type": "document",
							"source": Record{
								"type":       "base64",
								"media_type": "application/pdf",
								"data":       "JVBERi0xLjQK",
							},
						},
					},
				},
			},
		})
		if pdfStatus != http.StatusBadRequest || !strings.Contains(string(pdfBody), "document") {
			t.Fatalf("expected HTTP 400 mentioning document for Anthropic PDF cross-protocol, got %d body=%s", pdfStatus, string(pdfBody))
		}

		// 4b. Gemini thoughtSignature part -> HTTP 400
		sigStatus, _, sigBody := postJSON("/v1beta/models/gemini-cross-pro:streamGenerateContent?alt=sse", map[string]string{
			"x-goog-api-key": "AIza-client-gemini",
		}, Record{
			"contents": []any{
				Record{
					"role": "model",
					"parts": []any{
						Record{
							"text":             "signed reasoning block",
							"thoughtSignature": "Cg1zaWduYXR1cmU=",
						},
					},
				},
			},
		})
		if sigStatus != http.StatusBadRequest || !strings.Contains(string(sigBody), "thoughtSignature") {
			t.Fatalf("expected HTTP 400 mentioning thoughtSignature for Gemini cross-protocol, got %d body=%s", sigStatus, string(sigBody))
		}

		// 4c. OpenAI Responses reasoning.encrypted_content -> HTTP 400
		encStatus, _, encBody := postJSON("/v1/responses", map[string]string{
			"Authorization": "Bearer sk-client-codex",
		}, Record{
			"model":  "codex-anth-1",
			"stream": true,
			"input": []any{
				Record{
					"type":              "reasoning",
					"id":                "rs_neg_1",
					"encrypted_content": "gAAAAABCrossProtocolOpaqueReasoning==",
				},
			},
		})
		if encStatus != http.StatusBadRequest || !strings.Contains(string(encBody), "reasoning.encrypted_content") {
			t.Fatalf("expected HTTP 400 mentioning reasoning.encrypted_content for Responses cross-protocol, got %d body=%s", encStatus, string(encBody))
		}

		afterHits := openaiPrimaryHits.Load() + openaiFallbackHits.Load() + anthropicUpHits.Load() + geminiUpHits.Load()
		if afterHits != beforeHits {
			t.Fatalf("strict fidelity negative controls leaked %d upstream hit(s) (before=%d after=%d)", afterHits-beforeHits, beforeHits, afterHits)
		}
	})

	secretLeakMu.Lock()
	leaks := append([]string(nil), secretLeakErrors...)
	secretLeakMu.Unlock()
	if len(leaks) > 0 {
		t.Fatalf("Role-2 compiler secret leaked to upstream(s): %v", leaks)
	}
}
