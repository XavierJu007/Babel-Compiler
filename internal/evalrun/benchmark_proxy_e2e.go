package evalrun

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	BenchmarkModeCompiler = "compiler"
	BenchmarkModeProxyE2E = "proxy-e2e"
)

// BenchmarkProxyE2ESummary summarizes proxy-e2e protocol coverage, streaming,
// cache-prefix checks, and /healthz deltas observed during a proxy-e2e benchmark run.
type BenchmarkProxyE2ESummary struct {
	ProtocolsRouted         map[string]int `json:"protocols_routed"`
	StreamRequested         bool           `json:"stream_requested"`
	StreamResponses         int            `json:"stream_responses"`
	ToolHistoryCases        int            `json:"tool_history_cases"`
	CachePrefixGuardChecked int            `json:"cache_prefix_guard_checked"`
	HealthzDelta            Record         `json:"healthz_delta,omitempty"`
}

func resolveProxyE2EProtocol(caseProtocol, override string) (proto, path string) {
	p := strings.ToLower(strings.TrimSpace(override))
	if p == "" || p == "auto" {
		p = strings.ToLower(strings.TrimSpace(caseProtocol))
	}
	switch p {
	case "anthropic":
		return "anthropic", "/v1/messages"
	case "responses":
		return "responses", "/v1/responses"
	default:
		return "openai", "/v1/chat/completions"
	}
}

func normalizeUpstreamBaseForProxy(raw string) string {
	u := strings.TrimRight(strings.TrimSpace(raw), "/")
	for _, suffix := range []string{
		"/v1/chat/completions",
		"/chat/completions",
		"/v1/messages",
		"/messages",
		"/v1/responses",
		"/responses",
		"/v1",
	} {
		if strings.HasSuffix(strings.ToLower(u), suffix) {
			u = strings.TrimRight(u[:len(u)-len(suffix)], "/")
			break
		}
	}
	return u
}

// buildProxyE2EPayload converts an EffectivePrompt into a native wire payload for
// /v1/chat/completions, /v1/messages, or /v1/responses, including multi-turn tool
// call/result history, optional cache-control prefix markers, and optional SSE streaming.
func buildProxyE2EPayload(proto, model string, prompt EffectivePrompt, stream, withCacheControl bool) Record {
	switch proto {
	case "anthropic":
		return buildAnthropicProxyE2EPayload(model, prompt, stream, withCacheControl)
	case "responses":
		return buildResponsesProxyE2EPayload(model, prompt, stream, withCacheControl)
	default:
		return buildOpenAIChatProxyE2EPayload(model, prompt, stream, withCacheControl)
	}
}

func buildOpenAIChatProxyE2EPayload(model string, prompt EffectivePrompt, stream, withCacheControl bool) Record {
	msgs := make([]Record, 0, 1+len(prompt.Messages)+2)
	sysMsg := Record{"role": "system", "content": prompt.SystemPrompt}
	if withCacheControl {
		sysMsg["cache_control"] = Record{"type": "ephemeral"}
	}
	msgs = append(msgs, sysMsg)

	synthIdx := 0
	for _, m := range prompt.Messages {
		if m.Role == "tool" {
			synthIdx++
			callID := m.ToolCallID
			if callID == "" {
				callID = fmt.Sprintf("call_bench_%d", synthIdx)
			}
			toolName := m.ToolName
			if toolName == "" {
				toolName = "workspace_tool"
			}
			// Emit matching assistant tool_call before tool result so proxy turn tracking
			// recognizes realistic multi-turn tool history cleanly.
			msgs = append(msgs, Record{
				"role":    "assistant",
				"content": "",
				"tool_calls": []Record{
					{
						"id":   callID,
						"type": "function",
						"function": Record{
							"name":      toolName,
							"arguments": "{}",
						},
					},
				},
			})
			msgs = append(msgs, Record{
				"role":         "tool",
				"tool_call_id": callID,
				"content":      m.Content,
			})
			continue
		}
		msgs = append(msgs, Record{"role": m.Role, "content": m.Content})
	}

	payload := Record{
		"model":       model,
		"temperature": 0,
		"max_tokens":  512,
		"messages":    msgs,
	}
	if withCacheControl {
		payload["prompt_cache_key"] = "babel-benchmark-prefix-guard"
	}
	if stream {
		payload["stream"] = true
		payload["stream_options"] = Record{"include_usage": true}
	}
	if len(prompt.Tools) > 0 {
		tools := make([]Record, 0, len(prompt.Tools))
		for _, t := range prompt.Tools {
			props := Record{}
			for pname, ptype := range t.ParamTypes {
				props[pname] = Record{"type": ptype}
			}
			tools = append(tools, Record{
				"type": "function",
				"function": Record{
					"name":        t.Name,
					"description": t.Description,
					"parameters": Record{
						"type":       "object",
						"properties": props,
						"required":   t.RequiredParams,
					},
				},
			})
		}
		payload["tools"] = tools
	}
	return payload
}

func buildAnthropicProxyE2EPayload(model string, prompt EffectivePrompt, stream, withCacheControl bool) Record {
	sysBlock := Record{"type": "text", "text": prompt.SystemPrompt}
	if withCacheControl {
		sysBlock["cache_control"] = Record{"type": "ephemeral"}
	}
	msgs := make([]Record, 0, len(prompt.Messages)+2)
	synthIdx := 0
	for _, m := range prompt.Messages {
		if m.Role == "tool" {
			synthIdx++
			callID := m.ToolCallID
			if callID == "" {
				callID = fmt.Sprintf("toolu_bench_%d", synthIdx)
			}
			toolName := m.ToolName
			if toolName == "" {
				toolName = "workspace_tool"
			}
			msgs = append(msgs, Record{
				"role": "assistant",
				"content": []Record{
					{"type": "tool_use", "id": callID, "name": toolName, "input": Record{}},
				},
			})
			msgs = append(msgs, Record{
				"role": "user",
				"content": []Record{
					{"type": "tool_result", "tool_use_id": callID, "content": m.Content},
				},
			})
			continue
		}
		role := m.Role
		if role != "user" && role != "assistant" {
			role = "user"
		}
		msgs = append(msgs, Record{"role": role, "content": m.Content})
	}
	if len(msgs) == 0 {
		msgs = append(msgs, Record{"role": "user", "content": "Proceed."})
	}

	payload := Record{
		"model":       model,
		"max_tokens":  512,
		"temperature": 0,
		"system":      []Record{sysBlock},
		"messages":    msgs,
	}
	if stream {
		payload["stream"] = true
	}
	if len(prompt.Tools) > 0 {
		tools := make([]Record, 0, len(prompt.Tools))
		for _, t := range prompt.Tools {
			props := Record{}
			for pname, ptype := range t.ParamTypes {
				props[pname] = Record{"type": ptype}
			}
			tools = append(tools, Record{
				"name":        t.Name,
				"description": t.Description,
				"input_schema": Record{
					"type":       "object",
					"properties": props,
					"required":   t.RequiredParams,
				},
			})
		}
		payload["tools"] = tools
	}
	return payload
}

func buildResponsesProxyE2EPayload(model string, prompt EffectivePrompt, stream, withCacheControl bool) Record {
	input := make([]Record, 0, len(prompt.Messages)+2)
	synthIdx := 0
	for _, m := range prompt.Messages {
		if m.Role == "tool" {
			synthIdx++
			callID := m.ToolCallID
			if callID == "" {
				callID = fmt.Sprintf("fc_bench_%d", synthIdx)
			}
			toolName := m.ToolName
			if toolName == "" {
				toolName = "workspace_tool"
			}
			input = append(input, Record{
				"type":      "function_call",
				"call_id":   callID,
				"name":      toolName,
				"arguments": "{}",
			})
			input = append(input, Record{
				"type":    "function_call_output",
				"call_id": callID,
				"output":  m.Content,
			})
			continue
		}
		role := m.Role
		partType := "input_text"
		if role == "assistant" {
			partType = "output_text"
		} else if role != "user" {
			role = "user"
		}
		input = append(input, Record{
			"type": "message",
			"role": role,
			"content": []Record{
				{"type": partType, "text": m.Content},
			},
		})
	}

	payload := Record{
		"model":        model,
		"instructions": prompt.SystemPrompt,
		"input":        input,
	}
	if withCacheControl {
		payload["prompt_cache_key"] = "babel-benchmark-prefix-guard"
	}
	if stream {
		payload["stream"] = true
	}
	if len(prompt.Tools) > 0 {
		tools := make([]Record, 0, len(prompt.Tools))
		for _, t := range prompt.Tools {
			props := Record{}
			for pname, ptype := range t.ParamTypes {
				props[pname] = Record{"type": ptype}
			}
			tools = append(tools, Record{
				"type":        "function",
				"name":        t.Name,
				"description": t.Description,
				"parameters": Record{
					"type":       "object",
					"properties": props,
					"required":   t.RequiredParams,
				},
			})
		}
		payload["tools"] = tools
	}
	return payload
}

type parsedProxyE2EResponse struct {
	text             string
	toolCalls        []ParsedToolCall
	promptTokens     int
	completionTokens int
	cachedTokens     int
	streamed         bool
	parseErr         string
}

func parseProxyE2EResponse(proto, contentType string, raw []byte) parsedProxyE2EResponse {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.Contains(ct, "text/event-stream") || bytes.HasPrefix(bytes.TrimSpace(raw), []byte("data:")) || bytes.HasPrefix(bytes.TrimSpace(raw), []byte("event:")) {
		return parseProxyE2ESSE(proto, raw)
	}
	body, err := DecodeRecord(raw)
	if err != nil {
		return parsedProxyE2EResponse{parseErr: "invalid_json"}
	}
	return parseProxyE2EJSON(proto, body)
}

func parseProxyE2EJSON(proto string, body Record) parsedProxyE2EResponse {
	var out parsedProxyE2EResponse
	switch proto {
	case "anthropic":
		var texts []string
		for _, blk := range array(body["content"]) {
			bm := object(blk)
			if bm == nil {
				continue
			}
			switch textValue(bm["type"]) {
			case "text":
				if t := textValue(bm["text"]); t != "" {
					texts = append(texts, t)
				}
			case "tool_use":
				name := textValue(bm["name"])
				if name != "" {
					args := object(bm["input"])
					if args == nil {
						args = map[string]any{}
					}
					out.toolCalls = append(out.toolCalls, ParsedToolCall{Name: name, Arguments: args})
				}
			}
		}
		out.text = strings.Join(texts, "")
		if usage := object(body["usage"]); usage != nil {
			inTok, _ := integer(usage["input_tokens"])
			cacheCreate, _ := integer(usage["cache_creation_input_tokens"])
			cacheRead, _ := integer(usage["cache_read_input_tokens"])
			outTok, _ := integer(usage["output_tokens"])
			out.promptTokens = int(inTok + cacheCreate + cacheRead)
			out.cachedTokens = int(cacheRead)
			out.completionTokens = int(outTok)
		}
	case "responses":
		var texts []string
		for _, item := range array(body["output"]) {
			im := object(item)
			if im == nil {
				continue
			}
			switch textValue(im["type"]) {
			case "message":
				for _, part := range array(im["content"]) {
					if pm := object(part); pm != nil {
						if t := textValue(pm["text"]); t != "" {
							texts = append(texts, t)
						}
					}
				}
			case "function_call":
				name := textValue(im["name"])
				if name != "" {
					args := map[string]any{}
					if rawArgs, ok := im["arguments"].(string); ok && strings.TrimSpace(rawArgs) != "" {
						if rec, err := DecodeRecord([]byte(rawArgs)); err == nil && rec != nil {
							args = rec
						}
					} else if rec := object(im["arguments"]); rec != nil {
						args = rec
					}
					out.toolCalls = append(out.toolCalls, ParsedToolCall{Name: name, Arguments: args})
				}
			}
		}
		if len(texts) == 0 {
			if ot := textValue(body["output_text"]); ot != "" {
				texts = append(texts, ot)
			}
		}
		out.text = strings.Join(texts, "")
		if usage := object(body["usage"]); usage != nil {
			inTok, _ := integer(usage["input_tokens"])
			outTok, _ := integer(usage["output_tokens"])
			out.promptTokens = int(inTok)
			out.completionTokens = int(outTok)
			if det := object(usage["input_tokens_details"]); det != nil {
				if ct, ok := integer(det["cached_tokens"]); ok {
					out.cachedTokens = int(ct)
				}
			}
		}
	default:
		out.text = extractConsumerMessageText(body)
		out.toolCalls = ExtractConsumerToolCalls(body)
		if usage := object(body["usage"]); usage != nil {
			inTok, _ := integer(usage["prompt_tokens"])
			outTok, _ := integer(usage["completion_tokens"])
			out.promptTokens = int(inTok)
			out.completionTokens = int(outTok)
			if det := object(usage["prompt_tokens_details"]); det != nil {
				if ct, ok := integer(det["cached_tokens"]); ok {
					out.cachedTokens = int(ct)
				}
			}
		}
	}
	return out
}

func parseProxyE2ESSE(proto string, raw []byte) parsedProxyE2EResponse {
	out := parsedProxyE2EResponse{streamed: true}
	var textBuf strings.Builder

	type partialCall struct {
		name string
		args strings.Builder
	}
	callsByIdx := make(map[int]*partialCall)
	var currentEvent string

	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), maxResponseBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			currentEvent = ""
			continue
		}
		if strings.HasPrefix(line, "event:") {
			currentEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		ev, err := DecodeRecord([]byte(data))
		if err != nil {
			continue
		}

		switch proto {
		case "anthropic":
			evType := textValue(ev["type"])
			if evType == "" {
				evType = currentEvent
			}
			switch evType {
			case "message_start":
				if msg := object(ev["message"]); msg != nil {
					if usage := object(msg["usage"]); usage != nil {
						inTok, _ := integer(usage["input_tokens"])
						cc, _ := integer(usage["cache_creation_input_tokens"])
						cr, _ := integer(usage["cache_read_input_tokens"])
						out.promptTokens = int(inTok + cc + cr)
						out.cachedTokens = int(cr)
					}
				}
			case "content_block_start":
				idx64, _ := integer(ev["index"])
				if cb := object(ev["content_block"]); cb != nil && textValue(cb["type"]) == "tool_use" {
					callsByIdx[int(idx64)] = &partialCall{name: textValue(cb["name"])}
				}
			case "content_block_delta":
				idx64, _ := integer(ev["index"])
				if delta := object(ev["delta"]); delta != nil {
					switch textValue(delta["type"]) {
					case "text_delta":
						textBuf.WriteString(textValue(delta["text"]))
					case "input_json_delta":
						if pc := callsByIdx[int(idx64)]; pc != nil {
							pc.args.WriteString(textValue(delta["partial_json"]))
						}
					}
				}
			case "message_delta":
				if usage := object(ev["usage"]); usage != nil {
					if ot, ok := integer(usage["output_tokens"]); ok {
						out.completionTokens = int(ot)
					}
				}
			}

		case "responses":
			evType := textValue(ev["type"])
			if evType == "" {
				evType = currentEvent
			}
			switch evType {
			case "response.output_text.delta":
				textBuf.WriteString(textValue(ev["delta"]))
			case "response.completed":
				if respObj := object(ev["response"]); respObj != nil {
					parsed := parseProxyE2EJSON("responses", respObj)
					if parsed.text != "" && textBuf.Len() == 0 {
						textBuf.WriteString(parsed.text)
					}
					if len(parsed.toolCalls) > 0 {
						out.toolCalls = parsed.toolCalls
					}
					if parsed.promptTokens > 0 {
						out.promptTokens = parsed.promptTokens
						out.cachedTokens = parsed.cachedTokens
						out.completionTokens = parsed.completionTokens
					}
				}
			}

		default: // openai chat completions SSE
			for _, ch := range array(ev["choices"]) {
				cm := object(ch)
				if cm == nil {
					continue
				}
				if delta := object(cm["delta"]); delta != nil {
					if c := textValue(delta["content"]); c != "" {
						textBuf.WriteString(c)
					}
					for _, tc := range array(delta["tool_calls"]) {
						tm := object(tc)
						if tm == nil {
							continue
						}
						idx64, _ := integer(tm["index"])
						pc := callsByIdx[int(idx64)]
						if pc == nil {
							pc = &partialCall{}
							callsByIdx[int(idx64)] = pc
						}
						if fn := object(tm["function"]); fn != nil {
							if name := textValue(fn["name"]); name != "" {
								pc.name = name
							}
							if argChunk, ok := fn["arguments"].(string); ok {
								pc.args.WriteString(argChunk)
							}
						}
					}
				}
			}
			if usage := object(ev["usage"]); usage != nil {
				if pt, ok := integer(usage["prompt_tokens"]); ok && pt > 0 {
					out.promptTokens = int(pt)
				}
				if ct, ok := integer(usage["completion_tokens"]); ok && ct >= 0 {
					out.completionTokens = int(ct)
				}
				if det := object(usage["prompt_tokens_details"]); det != nil {
					if cached, ok := integer(det["cached_tokens"]); ok {
						out.cachedTokens = int(cached)
					}
				}
			}
		}
	}

	out.text = textBuf.String()
	if len(out.toolCalls) == 0 && len(callsByIdx) > 0 {
		indices := make([]int, 0, len(callsByIdx))
		for idx := range callsByIdx {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			pc := callsByIdx[idx]
			if pc.name == "" {
				continue
			}
			args := map[string]any{}
			if rawArgs := strings.TrimSpace(pc.args.String()); rawArgs != "" {
				if rec, err := DecodeRecord([]byte(rawArgs)); err == nil && rec != nil {
					args = rec
				}
			}
			out.toolCalls = append(out.toolCalls, ParsedToolCall{Name: pc.name, Arguments: args})
		}
	}
	return out
}

// RunBenchmarkProxyE2EOffline verifies native proxy wire-envelope construction
// (/v1/chat/completions, /v1/messages, /v1/responses), cache prefix hashing, tool
// history envelopes, and runs offline A/B/C/D evaluation with 0 network requests.
func RunBenchmarkProxyE2EOffline(cases []BenchmarkCase, datasetSHA string, arms []string, encoding string, pricing BenchmarkPricing, proxyProtocolOverride string, stream bool, streamWriter io.Writer) (BenchmarkRunSummary, error) {
	protocols := map[string]int{"openai": 0, "anthropic": 0, "responses": 0}
	toolHistoryCases := 0
	cachePrefixChecked := 0

	for _, c := range cases {
		proto, _ := resolveProxyE2EProtocol(c.Protocol, proxyProtocolOverride)
		protocols[proto]++
		ep := EffectivePrompt{
			SystemPrompt: c.SystemPrompt,
			Messages:     cloneMessages(c.Messages),
			Tools:        cloneTools(c.Tools),
		}
		for _, m := range ep.Messages {
			if m.Role == "tool" {
				toolHistoryCases++
				break
			}
		}
		// Verify both standard and cache-prefix-protected wire envelopes round-trip cleanly.
		payload := buildProxyE2EPayload(proto, "offline-envelope-check", ep, stream, false)
		raw, err := json.Marshal(payload)
		if err != nil {
			return BenchmarkRunSummary{}, fmt.Errorf("marshal proxy-e2e payload (%s/%s): %w", c.ID, proto, err)
		}
		if _, err := DecodeRecord(raw); err != nil {
			return BenchmarkRunSummary{}, fmt.Errorf("decode proxy-e2e payload (%s/%s): %w", c.ID, proto, err)
		}
		guarded := buildProxyE2EPayload(proto, "offline-envelope-check", ep, stream, true)
		guardedRaw, err := json.Marshal(guarded)
		if err != nil {
			return BenchmarkRunSummary{}, fmt.Errorf("marshal guarded proxy-e2e payload (%s/%s): %w", c.ID, proto, err)
		}
		guardedRec, err := DecodeRecord(guardedRaw)
		if err != nil {
			return BenchmarkRunSummary{}, fmt.Errorf("decode guarded proxy-e2e payload (%s/%s): %w", c.ID, proto, err)
		}
		if _, _, hasPrefix := computeProtectedPrefixHash(proto, guardedRec); !hasPrefix {
			return BenchmarkRunSummary{}, fmt.Errorf("proxy-e2e cache-prefix hash failed for %s (%s)", c.ID, proto)
		}
		cachePrefixChecked++
	}

	summary, err := RunBenchmarkOffline(cases, datasetSHA, arms, encoding, pricing, streamWriter)
	if err != nil {
		return BenchmarkRunSummary{}, err
	}
	summary.Operation = "benchmark_proxy_e2e_offline"
	summary.BenchmarkMode = BenchmarkModeProxyE2E
	summary.ExecutionDisclaimer = "Offline proxy-e2e envelope check + deterministic A/B/C/D benchmark (0 network requests). Validated native /v1/chat/completions, /v1/messages, and /v1/responses payloads, tool history turns, and cache-prefix hashes; pass --live with --endpoint to route traffic through a running Babel proxy."
	summary.ProxyE2E = &BenchmarkProxyE2ESummary{
		ProtocolsRouted:         protocols,
		StreamRequested:         stream,
		ToolHistoryCases:        toolHistoryCases,
		CachePrefixGuardChecked: cachePrefixChecked,
	}
	return summary, nil
}

// RunBenchmarkProxyE2E routes benchmark cases directly through real Babel transparent
// proxy endpoints (/v1/chat/completions, /v1/messages, /v1/responses), exercising real
// proxy block extraction, cache prefix guard, tool history protection, and streaming metering.
func RunBenchmarkProxyE2E(o benchmarkOptions, upstreamBase, consumerKey string, cases []BenchmarkCase, datasetSHA string, arms []string, writer io.Writer) (BenchmarkRunSummary, error) {
	started := time.Now()
	tc, err := NewBenchmarkTokenCounter(o.tokenEncoding)
	if err != nil {
		return BenchmarkRunSummary{}, err
	}
	reviewSummary := ComputeReviewStatus(cases, datasetSHA)
	if o.goldenOnly {
		reviewSummary.GoldenOnly = true
	}

	manifest := Record{
		"record_type":             "manifest",
		"format_version":          1,
		"started_at_utc":          time.Now().UTC().Format(time.RFC3339Nano),
		"operation":               "benchmark_live_proxy_e2e",
		"benchmark_mode":          BenchmarkModeProxyE2E,
		"dataset_version":         reviewSummary.DatasetVersion,
		"dataset_sha256":          datasetSHA,
		"semantic_fidelity_mode":  SemanticModeLiveUpstreamModel,
		"live_semantic_evaluated": true,
		"endpoint":                o.endpoint,
		"profile":                 o.profile,
		"local_profile":           o.localProfile,
		"consumer_endpoint":       upstreamBase,
		"consumer_model":          o.consumerModel,
		"consumer_key_env":        o.consumerKeyEnv,
		"proxy_protocol":          o.proxyProtocol,
		"stream":                  o.stream,
		"token_encoding":          tc.Encoding(),
		"arms_requested":          arms,
		"cases_total":             len(cases),
		"concurrency":             o.concurrency,
		"max_requests":            o.maxRequests,
		"pricing_snapshot":        o.pricing,
		"human_review_coverage":   reviewSummary,
	}
	if err := writeRecord(writer, manifest); err != nil {
		return BenchmarkRunSummary{}, err
	}

	var requestsUsed atomic.Int64
	var skippedBudget atomic.Int64
	reserveRequest := func() bool {
		for {
			cur := requestsUsed.Load()
			if cur >= int64(o.maxRequests) {
				return false
			}
			if requestsUsed.CompareAndSwap(cur, cur+1) {
				return true
			}
		}
	}

	client, closeIdle := newDirectHTTPClient(o.timeout)
	defer closeIdle()

	beforeHealth, hasBeforeHealth := fetchReplayProxyHealth(client, o.endpoint)

	var protoMu sync.Mutex
	protocolsRouted := map[string]int{"openai": 0, "anthropic": 0, "responses": 0}
	var streamResponses atomic.Int64
	var toolHistoryCases atomic.Int64

	evalOneCase := func(c BenchmarkCase) BenchmarkCaseObservation {
		origPrompt := EffectivePrompt{
			SystemPrompt: c.SystemPrompt,
			Messages:     cloneMessages(c.Messages),
			Tools:        cloneTools(c.Tools),
		}
		for _, m := range origPrompt.Messages {
			if m.Role == "tool" {
				toolHistoryCases.Add(1)
				break
			}
		}
		proto, proxyPath := resolveProxyE2EProtocol(c.Protocol, o.proxyProtocol)
		protoMu.Lock()
		protocolsRouted[proto]++
		protoMu.Unlock()

		origTokens := tc.Count(origPrompt.FullText())
		obs := BenchmarkCaseObservation{
			RecordType:   "observation",
			Operation:    "benchmark_live_proxy_e2e",
			CaseID:       c.ID,
			Scenario:     c.Scenario,
			SubScenario:  c.SubScenario,
			Language:     c.Language,
			Protocol:     proto,
			ReviewStatus: c.ReviewStatus,
			Arms:         make(map[string]BenchmarkArmObservation, len(arms)),
		}

		payload := buildProxyE2EPayload(proto, o.consumerModel, origPrompt, o.stream, false)
		rawBody, marshalErr := json.Marshal(payload)

		for _, arm := range arms {
			armObs := BenchmarkArmObservation{
				Arm:             arm,
				ArmName:         BenchmarkArmNames[arm],
				OriginalTokens:  origTokens,
				EffectiveTokens: origTokens,
				ProxyProtocol:   proto,
				ProxyPath:       proxyPath,
				Streamed:        o.stream,
			}
			if marshalErr != nil {
				armObs.Error = "marshal_payload_failed"
				obs.Arms[arm] = armObs
				continue
			}
			if !reserveRequest() {
				skippedBudget.Add(1)
				armObs.SkippedByBudget = true
				obs.Arms[arm] = armObs
				continue
			}

			targetURL := strings.TrimRight(o.endpoint, "/") + proxyPath
			req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(rawBody))
			if err != nil {
				armObs.Error = "request_build_failed"
				obs.Arms[arm] = armObs
				continue
			}
			req.Header.Set("Content-Type", "application/json")
			switch proto {
			case "anthropic":
				req.Header.Set("x-api-key", consumerKey)
				req.Header.Set("anthropic-version", "2023-06-01")
			default:
				req.Header.Set("Authorization", "Bearer "+consumerKey)
			}
			req.Header.Set("X-Upstream-BaseURL", upstreamBase)
			if len(c.Domains) > 0 {
				req.Header.Set("X-Babel-Domains", strings.Join(c.Domains, ","))
			}

			// Route each arm through real transparent proxy policies.
			switch arm {
			case "A":
				req.Header.Set("X-Babel-Bypass", "true")
				armObs.StrategyDetail = "proxy_bypass_raw"
			case "B":
				prof := o.localProfile
				if prof == "" {
					prof = o.profile
				}
				if prof != "" {
					req.Header.Set("X-Babel-Profile", prof)
				}
				req.Header.Set("X-Babel-Skip-Cache-Control", "true")
				req.Header.Set("X-Babel-Compress-Tool-Results", "true")
				req.Header.Set("X-Babel-Tool-Result-Distill", "aggressive")
				req.Header.Set("X-Babel-Compress-Tool-Descriptions", "true")
			case "C":
				if o.profile != "" {
					req.Header.Set("X-Babel-Profile", o.profile)
				}
				req.Header.Set("X-Babel-Skip-Cache-Control", "true")
				req.Header.Set("X-Babel-Compress-Tool-Results", "false")
				req.Header.Set("X-Babel-Tool-Result-Distill", "off")
			case "D":
				if o.profile != "" {
					req.Header.Set("X-Babel-Profile", o.profile)
				}
				req.Header.Set("X-Babel-Skip-Cache-Control", "true")
				req.Header.Set("X-Babel-Compress-Tool-Results", "true")
				req.Header.Set("X-Babel-Tool-Result-Distill", "aggressive")
				req.Header.Set("X-Babel-Compress-Tool-Descriptions", "true")
			}

			reqStart := time.Now()
			resp, reqErr := client.Do(req)
			if reqErr != nil {
				armObs.Error = "proxy_transport_error"
				armObs.Grade = CaseArmGrade{
					ConstraintsTotal: len(c.Rubric.Constraints),
					LiteralsTotal:    len(c.Rubric.RequiredLiterals),
					NumbersTotal:     len(c.Rubric.RequiredNumbers),
					HasToolCheck:     c.Rubric.ExpectedTool != nil,
					FailureReasons:   []string{"proxy_transport_error"},
				}
				obs.Arms[arm] = armObs
				continue
			}
			respRaw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
			_ = resp.Body.Close()
			roundtripMS := float64(time.Since(reqStart).Microseconds()) / 1000.0

			babelStatus := strings.TrimSpace(resp.Header.Get("X-Babel-Status"))
			armObs.ProxyStatus = babelStatus
			if v, parseErr := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("X-Babel-Compile-Ms")), 64); parseErr == nil && v >= 0 {
				armObs.ExtraLatencyMS = v
			} else if arm != "A" {
				armObs.ExtraLatencyMS = roundtripMS
			}

			hdrOrig, _ := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Babel-Original-Tokens")))
			hdrSaved, _ := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Babel-Saved-Tokens")))

			if readErr != nil || len(respRaw) > maxResponseBytes || resp.StatusCode != http.StatusOK {
				armObs.Error = fmt.Sprintf("proxy_http_%d", resp.StatusCode)
				armObs.Grade = CaseArmGrade{
					ConstraintsTotal: len(c.Rubric.Constraints),
					LiteralsTotal:    len(c.Rubric.RequiredLiterals),
					NumbersTotal:     len(c.Rubric.RequiredNumbers),
					HasToolCheck:     c.Rubric.ExpectedTool != nil,
					FailureReasons:   []string{armObs.Error},
				}
				obs.Arms[arm] = armObs
				continue
			}

			parsed := parseProxyE2EResponse(proto, resp.Header.Get("Content-Type"), respRaw)
			if parsed.streamed {
				armObs.Streamed = true
				streamResponses.Add(1)
			}
			if parsed.parseErr != "" || (strings.TrimSpace(parsed.text) == "" && len(parsed.toolCalls) == 0) {
				errCode := parsed.parseErr
				if errCode == "" {
					errCode = "empty_proxy_response"
				}
				armObs.Error = errCode
				armObs.Grade = CaseArmGrade{
					ConstraintsTotal: len(c.Rubric.Constraints),
					LiteralsTotal:    len(c.Rubric.RequiredLiterals),
					NumbersTotal:     len(c.Rubric.RequiredNumbers),
					HasToolCheck:     c.Rubric.ExpectedTool != nil,
					FailureReasons:   []string{errCode},
				}
				obs.Arms[arm] = armObs
				continue
			}

			// Classify proxy adoption/fallback from real X-Babel-Status header.
			switch babelStatus {
			case "adopted", "local_fast", "cache_hit":
				armObs.Adopted = true
				armObs.StrategyDetail = "proxy_" + babelStatus
				if babelStatus == "cache_hit" {
					armObs.CacheHit = true
				}
			case "bypass":
				armObs.StrategyDetail = "proxy_bypass_raw"
			case "budget_timeout", "validation_failed", "circuit_open":
				armObs.Fallback = true
				armObs.FallbackReason = babelStatus
				armObs.StrategyDetail = "proxy_" + babelStatus
			default:
				if arm != "A" && hdrSaved > 0 {
					armObs.Adopted = true
					armObs.StrategyDetail = "proxy_adopted"
				} else if arm != "A" {
					armObs.Fallback = true
					if babelStatus != "" {
						armObs.FallbackReason = babelStatus
					} else {
						armObs.FallbackReason = "proxy_passthrough"
					}
					armObs.StrategyDetail = armObs.FallbackReason
				}
			}

			// Align token accounting strictly on consistent billing basis across arms.
			if parsed.promptTokens > 0 {
				if arm == "A" {
					armObs.OriginalTokens = parsed.promptTokens
					armObs.EffectiveTokens = parsed.promptTokens
					armObs.SavedTokens = 0
				} else if armA, hasA := obs.Arms["A"]; hasA && armA.Error == "" && !armA.SkippedByBudget && armA.OriginalTokens > 0 {
					armObs.OriginalTokens = armA.OriginalTokens
					armObs.EffectiveTokens = parsed.promptTokens
					armObs.SavedTokens = armObs.OriginalTokens - armObs.EffectiveTokens
				} else if hdrOrig > 0 && hdrSaved >= 0 {
					armObs.OriginalTokens = hdrOrig
					armObs.EffectiveTokens = hdrOrig - hdrSaved
					armObs.SavedTokens = hdrSaved
				} else {
					armObs.EffectiveTokens = parsed.promptTokens
					armObs.SavedTokens = armObs.OriginalTokens - armObs.EffectiveTokens
				}
			} else if hdrOrig > 0 && arm != "A" {
				armObs.OriginalTokens = hdrOrig
				armObs.EffectiveTokens = hdrOrig - hdrSaved
				armObs.SavedTokens = hdrSaved
			}

			// Grade honestly: when proxy bypassed or kept original unchanged, we know the exact
			// prompt forwarded was origPrompt; when proxy rewrote internally, never fabricate
			// prompt-level literal/numeric preservation without direct observation.
			if arm == "A" || !armObs.Adopted {
				armObs.Grade = GradeBenchmarkResponseLiveWithPrompt(c, origPrompt, parsed.text, parsed.toolCalls)
			} else {
				armObs.Grade = GradeBenchmarkResponseLive(c, parsed.text, parsed.toolCalls)
			}

			obs.Arms[arm] = armObs
		}
		return obs
	}

	results := make([]BenchmarkCaseObservation, len(cases))
	if o.concurrency <= 1 || len(cases) <= 1 {
		for i, c := range cases {
			results[i] = evalOneCase(c)
		}
	} else {
		workers := o.concurrency
		if workers > len(cases) {
			workers = len(cases)
		}
		jobs := make(chan int, len(cases))
		for i := range cases {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobs {
					results[idx] = evalOneCase(cases[idx])
				}
			}()
		}
		wg.Wait()
	}

	afterHealth, hasAfterHealth := fetchReplayProxyHealth(client, o.endpoint)
	var healthDelta Record
	if hasBeforeHealth && hasAfterHealth {
		healthDelta = Record{
			"requests_total":               afterHealth.RequestsTotal - beforeHealth.RequestsTotal,
			"adopted_total":                afterHealth.AdoptedTotal - beforeHealth.AdoptedTotal,
			"adopted_saved_tokens_total":   afterHealth.AdoptedSavedTokensTotal - beforeHealth.AdoptedSavedTokensTotal,
			"tool_result_compacted_total":  afterHealth.ToolResultCompactedTotal - beforeHealth.ToolResultCompactedTotal,
			"tool_result_distilled_total":  afterHealth.ToolResultDistilledTotal - beforeHealth.ToolResultDistilledTotal,
			"cache_hit_total":              afterHealth.CacheHitTotal - beforeHealth.CacheHitTotal,
			"cache_prefix_protected_total": afterHealth.CachePrefixProtected - beforeHealth.CachePrefixProtected,
			"compiler_total_tokens":        afterHealth.CompilerTotalTokens - beforeHealth.CompilerTotalTokens,
			"net_saved_tokens":             afterHealth.NetSavedTokens - beforeHealth.NetSavedTokens,
		}
	}

	globalAcc := make(map[string]*armAccumulator, len(arms))
	for _, arm := range arms {
		globalAcc[arm] = newArmAccumulator(arm)
	}
	scenarioAcc := make(map[string]map[string]*armAccumulator)
	scenarioCounts := make(map[string]int)

	enc := json.NewEncoder(writer)
	enc.SetEscapeHTML(false)
	for _, obs := range results {
		scenarioCounts[obs.Scenario]++
		if _, ok := scenarioAcc[obs.Scenario]; !ok {
			scenarioAcc[obs.Scenario] = make(map[string]*armAccumulator, len(arms))
			for _, arm := range arms {
				scenarioAcc[obs.Scenario][arm] = newArmAccumulator(arm)
			}
		}
		for _, arm := range arms {
			if ao, ok := obs.Arms[arm]; ok {
				globalAcc[arm].add(ao)
				scenarioAcc[obs.Scenario][arm].add(ao)
			}
		}
		if err := enc.Encode(obs); err != nil {
			return BenchmarkRunSummary{}, err
		}
	}

	summary := buildBenchmarkSummary(
		"benchmark_live_proxy_e2e",
		BenchmarkModeProxyE2E,
		SemanticModeLiveUpstreamModel,
		true,
		"Live proxy-e2e A/B/C/D evaluation routed directly through Babel transparent proxy endpoints (/v1/chat/completions, /v1/messages, /v1/responses). Measures real proxy block extraction, tool history protection, cache prefix guard, and streaming metering.",
		reviewSummary,
		tc.Encoding(),
		o.pricing,
		arms,
		len(cases),
		requestsUsed.Load(),
		skippedBudget.Load(),
		elapsed(started),
		results,
		globalAcc,
		scenarioAcc,
		scenarioCounts,
	)
	summary.ProxyE2E = &BenchmarkProxyE2ESummary{
		ProtocolsRouted:  protocolsRouted,
		StreamRequested:  o.stream,
		StreamResponses:  int(streamResponses.Load()),
		ToolHistoryCases: int(toolHistoryCases.Load()),
		HealthzDelta:     healthDelta,
	}

	if err := enc.Encode(summary); err != nil {
		return BenchmarkRunSummary{}, err
	}
	return summary, nil
}
