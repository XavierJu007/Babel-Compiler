package evalrun

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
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

// ProxyE2EArmContract records the pre-flight policy/profile verification, warmup-drain
// boundary, operating-cost observability, observed strategies, and comparability verdict
// for a single arm in live proxy-e2e mode (A-P2-08 & A-P2-09).
type ProxyE2EArmContract struct {
	Arm                          string         `json:"arm"`
	RequiredContract             string         `json:"required_contract"`
	ProfileRequested             string         `json:"profile_requested,omitempty"`
	ProfileStrategyPreset        string         `json:"profile_strategy_preset,omitempty"`
	CompilerConfigured           *bool          `json:"compiler_configured,omitempty"`
	PolicyAsyncWarmup            *bool          `json:"policy_async_warmup,omitempty"`
	PolicyLocalFastPath          *bool          `json:"policy_local_fast_path,omitempty"`
	WarmupDrained                bool           `json:"warmup_drained"`
	WarmupDrainMethod            string         `json:"warmup_drain_method,omitempty"`
	OperatingCostObserved        bool           `json:"operating_cost_observed"`
	OperatingCostSource          string         `json:"operating_cost_source,omitempty"`
	ObservedStrategyDistribution map[string]int `json:"observed_strategy_distribution,omitempty"`
	ContractSatisfied            bool           `json:"contract_satisfied"`
	Comparable                   bool           `json:"comparable"`
	ComparabilityStatus          string         `json:"comparability_status"`
	NonComparableReason          string         `json:"non_comparable_reason,omitempty"`
}

// BenchmarkProxyE2ESummary summarizes proxy-e2e protocol coverage, streaming,
// cache-prefix checks, arm execution contracts, operating-cost observability,
// and /healthz deltas observed during a proxy-e2e benchmark run.
type BenchmarkProxyE2ESummary struct {
	ProtocolsRouted          map[string]int                 `json:"protocols_routed"`
	StreamRequested          bool                           `json:"stream_requested"`
	StreamResponses          int                            `json:"stream_responses"`
	ToolHistoryCases         int                            `json:"tool_history_cases"`
	CachePrefixGuardChecked  int                            `json:"cache_prefix_guard_checked"`
	OperatingCostObserved    bool                           `json:"operating_cost_observed"`
	GrossUpstreamSavingsOnly bool                           `json:"gross_upstream_savings_only,omitempty"`
	ArmContracts             map[string]ProxyE2EArmContract `json:"arm_contracts,omitempty"`
	HealthzDelta             Record                         `json:"healthz_delta,omitempty"`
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
		OperatingCostObserved:   true,
	}
	return summary, nil
}

type proxyServerProfileInfo struct {
	Name               string
	StrategyPreset     string
	CompilerConfigured bool
	Model              string
	ValidationMode     string
}

type proxyServerConfigSnapshot struct {
	Loaded        bool
	ActiveProfile string
	Profiles      map[string]proxyServerProfileInfo
	HasPolicy     bool
	AsyncWarmup   bool
	LocalFastPath bool
	ProxyMode     string
}

type proxyE2EHealthSnapshot struct {
	RequestsTotal            int64
	AdoptedTotal             int64
	AdoptedSavedTokensTotal  int64
	ToolResultCompactedTotal int64
	ToolResultDistilledTotal int64
	CacheHitTotal            int64
	CachePrefixProtected     int64

	HasROI                bool
	PureCompilerInTokens  int64
	PureCompilerOutTokens int64
	ValidatorInTokens     int64
	ValidatorOutTokens    int64
	CompilerTotalTokens   int64
	NetSavedTokens        int64
	PricingConfigured     bool
	CompilerCostUSD       float64
	ValidatorCostUSD      float64
	TotalOperatingCostUSD float64

	HasProxySpeed        bool
	AsyncWarmup          bool
	LocalFastPath        bool
	ProxyMode            string
	HasWarmupQueueFields bool
	WarmupInFlight       int64
	WarmupQueueDepth     int64

	ActiveProfileName   string
	ActiveProfilePreset string
	CompilerConfigured  bool
	HasCompilerInfo     bool
}

type proxyLedgerEntrySnapshot struct {
	RequestID             string
	Profile               string
	Outcome               string
	Strategy              string
	CompressionSource     string
	CacheHit              bool
	ReasonCode            string
	OriginalTokens        int64
	SentTokens            int64
	SavedTokens           int64
	CompilerInputTokens   int64
	CompilerOutputTokens  int64
	ValidatorInputTokens  int64
	ValidatorOutputTokens int64
	CompilerCostUSD       float64
	ValidatorCostUSD      float64
}

type proxyRequestLedgerLookup struct {
	RequestID             string
	Found                 bool
	Entry                 *proxyLedgerEntrySnapshot
	CompilerInputTokens   int64
	CompilerOutputTokens  int64
	ValidatorInputTokens  int64
	ValidatorOutputTokens int64
	CompilerCostUSD       float64
	ValidatorCostUSD      float64
	TotalOperatingCostUSD float64
}

func attachBabelAuthHeader(req *http.Request, authToken string) {
	if authToken != "" {
		req.Header.Set("X-Babel-Auth-Token", authToken)
	}
}

func fetchProxyE2EHealth(client *http.Client, endpoint string) (proxyE2EHealthSnapshot, bool) {
	var snap proxyE2EHealthSnapshot
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(endpoint, "/")+"/healthz", nil)
	if err != nil {
		return snap, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return snap, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return snap, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return snap, false
	}
	rec, err := DecodeRecord(raw)
	if err != nil || textValue(rec["status"]) != "ok" {
		return snap, false
	}
	if metrics := object(rec["metrics"]); metrics != nil {
		snap.RequestsTotal, _ = integer(metrics["requests_total"])
		snap.AdoptedTotal, _ = integer(metrics["adopted_total"])
		snap.AdoptedSavedTokensTotal, _ = integer(metrics["adopted_saved_tokens_total"])
		snap.ToolResultCompactedTotal, _ = integer(metrics["tool_result_compacted_total"])
		snap.ToolResultDistilledTotal, _ = integer(metrics["tool_result_distilled_total"])
		snap.CacheHitTotal, _ = integer(metrics["cache_hit_total"])
		snap.CachePrefixProtected, _ = integer(metrics["cache_prefix_protected_total"])
	}
	// Prefer process-lifetime session_roi over persisted ledger roi for per-arm deltas.
	roi := object(rec["session_roi"])
	if roi == nil {
		roi = object(rec["roi"])
	}
	if roi != nil {
		_, hasCompIn := integer(roi["compiler_input_tokens"])
		_, hasCompTot := integer(roi["compiler_total_tokens"])
		if hasCompIn || hasCompTot {
			snap.HasROI = true
			compIn, _ := integer(roi["compiler_input_tokens"])
			compOut, _ := integer(roi["compiler_output_tokens"])
			valIn, _ := integer(roi["validator_input_tokens"])
			valOut, _ := integer(roi["validator_output_tokens"])
			// Babel /healthz ROI reports compiler_input_tokens = pureCompIn + valIn
			// and compiler_output_tokens = pureCompOut + valOut; subtract validator
			// tokens to recover pure compiler tokens without double-counting.
			pureCompIn := compIn - valIn
			if pureCompIn < 0 {
				pureCompIn = 0
			}
			pureCompOut := compOut - valOut
			if pureCompOut < 0 {
				pureCompOut = 0
			}
			snap.PureCompilerInTokens = pureCompIn
			snap.PureCompilerOutTokens = pureCompOut
			snap.ValidatorInTokens = valIn
			snap.ValidatorOutTokens = valOut
			snap.CompilerTotalTokens, _ = integer(roi["compiler_total_tokens"])
			if snap.CompilerTotalTokens == 0 {
				snap.CompilerTotalTokens = pureCompIn + pureCompOut + valIn + valOut
			}
			snap.NetSavedTokens, _ = integer(roi["net_saved_tokens"])
			snap.PricingConfigured, _ = roi["pricing_configured"].(bool)
			if v, ok := reportNumber(roi["compiler_cost_usd_exact"]); ok {
				snap.CompilerCostUSD = v
			} else if v, ok := reportNumber(roi["compiler_cost_usd"]); ok {
				snap.CompilerCostUSD = v
			}
			if v, ok := reportNumber(roi["validator_cost_usd"]); ok {
				snap.ValidatorCostUSD = v
			}
			if v, ok := reportNumber(roi["total_operating_cost_usd"]); ok {
				snap.TotalOperatingCostUSD = v
			} else {
				snap.TotalOperatingCostUSD = snap.CompilerCostUSD + snap.ValidatorCostUSD
			}
		}
	}
	if ps := object(rec["proxy_speed"]); ps != nil {
		snap.HasProxySpeed = true
		snap.AsyncWarmup, _ = ps["async_warmup"].(bool)
		snap.LocalFastPath, _ = ps["local_fast_path"].(bool)
		snap.ProxyMode = strings.TrimSpace(textValue(ps["proxy_mode"]))
		inFlight, okIn := integer(ps["warmup_in_flight"])
		queueDepth, okQ := integer(ps["warmup_queue_depth"])
		if okIn && okQ {
			snap.HasWarmupQueueFields = true
			snap.WarmupInFlight = inFlight
			snap.WarmupQueueDepth = queueDepth
		}
	}
	if prof := object(rec["profile"]); prof != nil {
		snap.ActiveProfileName = strings.TrimSpace(textValue(prof["name"]))
		snap.ActiveProfilePreset = strings.ToLower(strings.TrimSpace(textValue(prof["strategy_preset"])))
	}
	if cp := object(rec["compiler_profile"]); cp != nil {
		if cfgd, ok := cp["configured"].(bool); ok {
			snap.HasCompilerInfo = true
			snap.CompilerConfigured = cfgd
		}
	}
	if !snap.HasCompilerInfo {
		if cs := strings.ToLower(strings.TrimSpace(textValue(rec["compiler_status"]))); cs != "" {
			snap.HasCompilerInfo = true
			snap.CompilerConfigured = cs != "unconfigured" && cs != "disabled" && cs != "local_only"
		}
	}
	return snap, true
}

func fetchProxyServerConfig(client *http.Client, endpoint, authToken string, fallbackHealth *proxyE2EHealthSnapshot) proxyServerConfigSnapshot {
	snap := proxyServerConfigSnapshot{
		Profiles: make(map[string]proxyServerProfileInfo),
	}
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(endpoint, "/")+"/api/config", nil)
	if err == nil {
		attachBabelAuthHeader(req, authToken)
		if resp, doErr := client.Do(req); doErr == nil {
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
			_ = resp.Body.Close()
			if readErr == nil && resp.StatusCode == http.StatusOK {
				if rec, decErr := DecodeRecord(raw); decErr == nil {
					snap.Loaded = true
					snap.ActiveProfile = strings.TrimSpace(textValue(rec["active_profile"]))
					if profiles := object(rec["profiles"]); profiles != nil {
						for name, rawProf := range profiles {
							pm := object(rawProf)
							if pm == nil {
								continue
							}
							preset := strings.ToLower(strings.TrimSpace(textValue(pm["strategy_preset"])))
							if preset == "" {
								preset = "balanced"
							}
							hasKey, _ := pm["has_api_key"].(bool)
							compConfigured := hasKey
							if cp := object(pm["compiler_profile"]); cp != nil {
								if cfgd, ok := cp["configured"].(bool); ok {
									compConfigured = cfgd
								}
							}
							snap.Profiles[name] = proxyServerProfileInfo{
								Name:               name,
								StrategyPreset:     preset,
								CompilerConfigured: compConfigured,
								Model:              strings.TrimSpace(textValue(pm["model"])),
								ValidationMode:     strings.TrimSpace(textValue(pm["validation_mode"])),
							}
						}
					}
					if ep := object(rec["effective_policy"]); ep != nil {
						snap.HasPolicy = true
						snap.AsyncWarmup, _ = ep["async_warmup"].(bool)
						snap.LocalFastPath, _ = ep["local_fast_path"].(bool)
						snap.ProxyMode = strings.TrimSpace(textValue(ep["proxy_mode"]))
					}
				}
			}
		}
	}
	if fallbackHealth != nil {
		if !snap.HasPolicy && fallbackHealth.HasProxySpeed {
			snap.HasPolicy = true
			snap.AsyncWarmup = fallbackHealth.AsyncWarmup
			snap.LocalFastPath = fallbackHealth.LocalFastPath
			snap.ProxyMode = fallbackHealth.ProxyMode
		}
		if fallbackHealth.ActiveProfileName != "" {
			if snap.ActiveProfile == "" {
				snap.ActiveProfile = fallbackHealth.ActiveProfileName
			}
			if _, exists := snap.Profiles[fallbackHealth.ActiveProfileName]; !exists {
				preset := fallbackHealth.ActiveProfilePreset
				if preset == "" {
					preset = "balanced"
				}
				snap.Profiles[fallbackHealth.ActiveProfileName] = proxyServerProfileInfo{
					Name:               fallbackHealth.ActiveProfileName,
					StrategyPreset:     preset,
					CompilerConfigured: fallbackHealth.HasCompilerInfo && fallbackHealth.CompilerConfigured,
				}
			}
		}
	}
	return snap
}

func updateProxyRuntimePolicy(client *http.Client, endpoint, authToken string, asyncWarmup, localFastPath bool) bool {
	payload := Record{
		"action":          "update_policy",
		"async_warmup":    asyncWarmup,
		"local_fast_path": localFastPath,
	}
	var buf bytes.Buffer
	if err := writeRecord(&buf, payload); err != nil {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(endpoint, "/")+"/api/logs", &buf)
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	attachBabelAuthHeader(req, authToken)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	_ = resp.Body.Close()
	if readErr != nil || resp.StatusCode != http.StatusOK {
		return false
	}
	rec, err := DecodeRecord(raw)
	if err != nil {
		return false
	}
	if ps := object(rec["proxy_speed"]); ps != nil {
		gotAsync, okA := ps["async_warmup"].(bool)
		gotLocal, okL := ps["local_fast_path"].(bool)
		if okA && okL {
			return gotAsync == asyncWarmup && gotLocal == localFastPath
		}
	}
	return textValue(rec["status"]) == "ok"
}

func drainProxyWarmupQueue(client *http.Client, endpoint string, asyncWarmupActive bool, maxWait time.Duration) (bool, string, proxyE2EHealthSnapshot, bool) {
	snap, ok := fetchProxyE2EHealth(client, endpoint)
	if !ok {
		return false, "healthz_unavailable", snap, false
	}
	if maxWait <= 0 {
		maxWait = 10 * time.Second
	}
	deadline := time.Now().Add(maxWait)
	if snap.HasWarmupQueueFields {
		for {
			if snap.WarmupInFlight <= 0 && snap.WarmupQueueDepth <= 0 {
				return true, "warmup_queue_counters", snap, true
			}
			if time.Now().After(deadline) {
				return false, "warmup_queue_timeout", snap, true
			}
			time.Sleep(50 * time.Millisecond)
			next, okNext := fetchProxyE2EHealth(client, endpoint)
			if !okNext {
				return false, "healthz_unavailable", snap, false
			}
			snap = next
		}
	}
	if !asyncWarmupActive {
		return true, "sync_no_async_warmup", snap, true
	}
	// Pre-R3 server without explicit warmup_in_flight/warmup_queue_depth fields:
	// wait briefly for compiler token totals to stabilize across consecutive snapshots.
	quiesceDeadline := time.Now().Add(minDuration(3*time.Second, maxWait))
	prevTokens := snap.CompilerTotalTokens
	stableSince := time.Now()
	for {
		time.Sleep(100 * time.Millisecond)
		next, okNext := fetchProxyE2EHealth(client, endpoint)
		if !okNext {
			return false, "healthz_unavailable", snap, false
		}
		snap = next
		if snap.CompilerTotalTokens == prevTokens {
			if time.Since(stableSince) >= 200*time.Millisecond {
				return true, "healthz_quiescence", snap, true
			}
		} else {
			prevTokens = snap.CompilerTotalTokens
			stableSince = time.Now()
		}
		if time.Now().After(quiesceDeadline) {
			return false, "healthz_quiescence_timeout", snap, true
		}
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func parseLedgerEntryRecord(em Record) *proxyLedgerEntrySnapshot {
	if em == nil {
		return nil
	}
	e := &proxyLedgerEntrySnapshot{
		RequestID:         strings.TrimSpace(textValue(em["request_id"])),
		Profile:           strings.TrimSpace(textValue(em["profile"])),
		Outcome:           strings.TrimSpace(textValue(em["outcome"])),
		Strategy:          strings.TrimSpace(textValue(em["strategy"])),
		CompressionSource: strings.TrimSpace(textValue(em["compression_source"])),
		ReasonCode:        strings.TrimSpace(textValue(em["reason_code"])),
	}
	e.CacheHit, _ = em["cache_hit"].(bool)
	e.OriginalTokens, _ = integer(em["original_tokens"])
	e.SentTokens, _ = integer(em["sent_tokens"])
	e.SavedTokens, _ = integer(em["saved_tokens"])
	e.CompilerInputTokens, _ = integer(em["compiler_input_tokens"])
	e.CompilerOutputTokens, _ = integer(em["compiler_output_tokens"])
	e.ValidatorInputTokens, _ = integer(em["validator_input_tokens"])
	e.ValidatorOutputTokens, _ = integer(em["validator_output_tokens"])
	e.CompilerCostUSD, _ = reportNumber(em["compiler_cost_usd"])
	e.ValidatorCostUSD, _ = reportNumber(em["validator_cost_usd"])
	return e
}

func fetchProxyRequestLedger(client *http.Client, endpoint, authToken, requestID string) (proxyRequestLedgerLookup, bool) {
	var out proxyRequestLedgerLookup
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return out, false
	}
	target := strings.TrimRight(endpoint, "/") + "/api/ledger?request_id=" + url.QueryEscape(requestID)
	backoffs := []time.Duration{25 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond}
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		req, err := http.NewRequest(http.MethodGet, target, nil)
		if err != nil {
			return out, false
		}
		attachBabelAuthHeader(req, authToken)
		resp, err := client.Do(req)
		if err != nil {
			return out, false
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return out, false
		}
		if resp.StatusCode == http.StatusNotFound && attempt < len(backoffs) {
			time.Sleep(backoffs[attempt])
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return out, false
		}
		rec, decErr := DecodeRecord(raw)
		if decErr != nil {
			return out, false
		}
		found, hasFound := rec["found"].(bool)
		if !hasFound || !found {
			if attempt < len(backoffs) {
				time.Sleep(backoffs[attempt])
				continue
			}
			return out, false
		}
		out.RequestID = strings.TrimSpace(textValue(rec["request_id"]))
		if out.RequestID == "" {
			out.RequestID = requestID
		}
		out.Found = true
		out.Entry = parseLedgerEntryRecord(object(rec["entry"]))
		if op := object(rec["operating_cost"]); op != nil {
			out.CompilerInputTokens, _ = integer(op["compiler_input_tokens"])
			out.CompilerOutputTokens, _ = integer(op["compiler_output_tokens"])
			out.ValidatorInputTokens, _ = integer(op["validator_input_tokens"])
			out.ValidatorOutputTokens, _ = integer(op["validator_output_tokens"])
			out.CompilerCostUSD, _ = reportNumber(op["compiler_cost_usd"])
			out.ValidatorCostUSD, _ = reportNumber(op["validator_cost_usd"])
			out.TotalOperatingCostUSD, _ = reportNumber(op["total_operating_cost_usd"])
		} else if out.Entry != nil {
			out.CompilerInputTokens = out.Entry.CompilerInputTokens
			out.CompilerOutputTokens = out.Entry.CompilerOutputTokens
			out.ValidatorInputTokens = out.Entry.ValidatorInputTokens
			out.ValidatorOutputTokens = out.Entry.ValidatorOutputTokens
			out.CompilerCostUSD = out.Entry.CompilerCostUSD
			out.ValidatorCostUSD = out.Entry.ValidatorCostUSD
			out.TotalOperatingCostUSD = out.CompilerCostUSD + out.ValidatorCostUSD
		}
		// If operating_cost tokens were zero, fall back to summing model_calls if populated.
		if out.CompilerInputTokens == 0 && out.CompilerOutputTokens == 0 && out.ValidatorInputTokens == 0 && out.ValidatorOutputTokens == 0 {
			for _, rawCall := range array(rec["model_calls"]) {
				cm := object(rawCall)
				if cm == nil {
					continue
				}
				purpose := strings.ToLower(strings.TrimSpace(textValue(cm["purpose"])))
				inTok, _ := integer(cm["input_tokens"])
				outTok, _ := integer(cm["output_tokens"])
				costUSD, _ := reportNumber(cm["cost_usd"])
				switch purpose {
				case "validator", "reader":
					out.ValidatorInputTokens += inTok
					out.ValidatorOutputTokens += outTok
					out.ValidatorCostUSD += costUSD
				default:
					out.CompilerInputTokens += inTok
					out.CompilerOutputTokens += outTok
					out.CompilerCostUSD += costUSD
				}
			}
			if out.TotalOperatingCostUSD == 0 {
				out.TotalOperatingCostUSD = out.CompilerCostUSD + out.ValidatorCostUSD
			}
		}
		return out, true
	}
	return out, false
}

func fetchProxyRecentLedgerEntries(client *http.Client, endpoint, authToken string) (map[string]*proxyLedgerEntrySnapshot, bool) {
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(endpoint, "/")+"/api/ledger?range=1h&limit=200", nil)
	if err != nil {
		return nil, false
	}
	attachBabelAuthHeader(req, authToken)
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	_ = resp.Body.Close()
	if readErr != nil || resp.StatusCode != http.StatusOK {
		return nil, false
	}
	rec, decErr := DecodeRecord(raw)
	if decErr != nil {
		return nil, false
	}
	entries := array(rec["recent_entries"])
	out := make(map[string]*proxyLedgerEntrySnapshot, len(entries))
	for _, rawEntry := range entries {
		e := parseLedgerEntryRecord(object(rawEntry))
		if e != nil && e.RequestID != "" {
			out[e.RequestID] = e
		}
	}
	return out, true
}

func distributeInt64(total int64, count, idx int) int {
	if total <= 0 || count <= 0 || idx < 0 || idx >= count {
		return 0
	}
	base := total / int64(count)
	rem := total % int64(count)
	if int64(idx) < rem {
		return int(base + 1)
	}
	return int(base)
}

func boolPtr(v bool) *bool { return &v }

func isLocalStrategyName(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "local_fast", "local_only", "tool_distill", "local_tool_schema", "distill", "proxy_local_fast":
		return true
	default:
		return false
	}
}

func isLLMOrCacheStrategyName(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "llm_compile", "llm", "adopted_llm", "cache_hit", "cached", "adopted_cache", "proxy_cache_hit":
		return true
	default:
		return false
	}
}

func isLLMStrategyName(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "llm_compile", "llm", "adopted_llm":
		return true
	default:
		return false
	}
}

// RunBenchmarkProxyE2E routes benchmark cases directly through real Babel transparent
// proxy endpoints (/v1/chat/completions, /v1/messages, /v1/responses), running arms in
// isolated phases (A -> B -> C -> D) with explicit warmup-drain boundaries, per-request
// & per-arm operating-cost correlation, full-request token accounting, and per-arm
// execution-contract verification (A-P2-08, A-P2-09, A-P2-10).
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

	authToken := strings.TrimSpace(os.Getenv("BABEL_AUTH_TOKEN"))

	beforeAllHealth, hasBeforeAllHealth := fetchProxyE2EHealth(client, o.endpoint)
	var fallbackHealthPtr *proxyE2EHealthSnapshot
	if hasBeforeAllHealth {
		fallbackHealthPtr = &beforeAllHealth
	}
	cfgSnap := fetchProxyServerConfig(client, o.endpoint, authToken, fallbackHealthPtr)

	hasOrigPolicy := cfgSnap.HasPolicy
	origAsyncWarmup := cfgSnap.AsyncWarmup
	origLocalFastPath := cfgSnap.LocalFastPath
	policyMutated := false
	defer func() {
		if policyMutated && hasOrigPolicy {
			_ = updateProxyRuntimePolicy(client, o.endpoint, authToken, origAsyncWarmup, origLocalFastPath)
		}
	}()

	type preparedCase struct {
		c          BenchmarkCase
		origPrompt EffectivePrompt
		origTokens int
		proto      string
		proxyPath  string
		rawBody    []byte
		marshalErr error
	}
	protocolsRouted := map[string]int{"openai": 0, "anthropic": 0, "responses": 0}
	var streamResponses atomic.Int64
	toolHistoryCases := 0
	prepared := make([]preparedCase, len(cases))
	results := make([]BenchmarkCaseObservation, len(cases))
	for i, c := range cases {
		origPrompt := EffectivePrompt{
			SystemPrompt: c.SystemPrompt,
			Messages:     cloneMessages(c.Messages),
			Tools:        cloneTools(c.Tools),
		}
		for _, m := range origPrompt.Messages {
			if m.Role == "tool" {
				toolHistoryCases++
				break
			}
		}
		proto, proxyPath := resolveProxyE2EProtocol(c.Protocol, o.proxyProtocol)
		protocolsRouted[proto]++
		origTokens := tc.Count(origPrompt.FullText())
		payload := buildProxyE2EPayload(proto, o.consumerModel, origPrompt, o.stream, false)
		rawBody, marshalErr := json.Marshal(payload)
		prepared[i] = preparedCase{
			c:          c,
			origPrompt: origPrompt,
			origTokens: origTokens,
			proto:      proto,
			proxyPath:  proxyPath,
			rawBody:    rawBody,
			marshalErr: marshalErr,
		}
		results[i] = BenchmarkCaseObservation{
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
	}

	// Execute arms in canonical isolated order: A -> B -> C -> D.
	armSet := make(map[string]bool, len(arms))
	for _, a := range arms {
		armSet[a] = true
	}
	execOrder := make([]string, 0, len(arms))
	for _, cand := range []string{"A", "B", "C", "D"} {
		if armSet[cand] {
			execOrder = append(execOrder, cand)
		}
	}

	hasArmB := armSet["B"]
	hasArmCorD := armSet["C"] || armSet["D"]
	armCDProfile := strings.TrimSpace(o.profile)
	if armCDProfile == "" {
		armCDProfile = cfgSnap.ActiveProfile
	}

	type armAsyncWarmupMeta struct {
		compIn  int64
		compOut int64
		valIn   int64
		valOut  int64
		costUSD float64
	}
	armContracts := make(map[string]ProxyE2EArmContract, len(arms))
	armAsyncMeta := make(map[string]armAsyncWarmupMeta, len(arms))

	compileBudgetStr := "30s"
	if o.timeout > 0 && o.timeout < 30*time.Second {
		compileBudgetStr = o.timeout.String()
	}

	for _, arm := range execOrder {
		contract := ProxyE2EArmContract{Arm: arm}
		var (
			armProfileName       string
			armProfileInfo       proxyServerProfileInfo
			armProfileFound      bool
			curPolicyVerified    bool
			curPolicyAsyncWarmup bool
			curPolicyLocalFast   bool
			restorePolicyAfter   bool
			prevAsyncForRestore  bool
			prevLocalForRestore  bool
		)

		switch arm {
		case "A":
			contract.RequiredContract = "raw_bypass"
		case "B":
			contract.RequiredContract = "local_only"
			// Never silently fall back to Arm D's profile when --local-profile is unset (A-P2-08).
			armProfileName = strings.TrimSpace(o.localProfile)
			contract.ProfileRequested = armProfileName
			if armProfileName != "" {
				if info, ok := cfgSnap.Profiles[armProfileName]; ok {
					armProfileInfo = info
					armProfileFound = true
					contract.ProfileStrategyPreset = info.StrategyPreset
					contract.CompilerConfigured = boolPtr(info.CompilerConfigured)
				}
			}
		case "C":
			contract.RequiredContract = "llm_compile_verify"
			armProfileName = armCDProfile
			contract.ProfileRequested = armProfileName
			if armProfileName != "" {
				if info, ok := cfgSnap.Profiles[armProfileName]; ok {
					armProfileInfo = info
					armProfileFound = true
					contract.ProfileStrategyPreset = info.StrategyPreset
					contract.CompilerConfigured = boolPtr(info.CompilerConfigured)
				}
			}
		case "D":
			contract.RequiredContract = "balanced_full_auto"
			armProfileName = armCDProfile
			contract.ProfileRequested = armProfileName
			if armProfileName != "" {
				if info, ok := cfgSnap.Profiles[armProfileName]; ok {
					armProfileInfo = info
					armProfileFound = true
					contract.ProfileStrategyPreset = info.StrategyPreset
					contract.CompilerConfigured = boolPtr(info.CompilerConfigured)
				}
			}
		}

		// Drain any prior background warmup before establishing arm policy & baseline snapshot.
		_, _, preHealth, hasPreHealth := drainProxyWarmupQueue(client, o.endpoint, origAsyncWarmup, minDuration(15*time.Second, o.timeout))
		if hasPreHealth && preHealth.HasProxySpeed {
			curPolicyVerified = true
			curPolicyAsyncWarmup = preHealth.AsyncWarmup
			curPolicyLocalFast = preHealth.LocalFastPath
		} else if cfgSnap.HasPolicy {
			curPolicyVerified = true
			curPolicyAsyncWarmup = cfgSnap.AsyncWarmup
			curPolicyLocalFast = cfgSnap.LocalFastPath
		}

		// Establish distinct per-arm runtime policies without touching babel.config.json on disk.
		if arm == "C" {
			if curPolicyVerified && (curPolicyAsyncWarmup || curPolicyLocalFast) {
				prevAsyncForRestore = curPolicyAsyncWarmup
				prevLocalForRestore = curPolicyLocalFast
				if updateProxyRuntimePolicy(client, o.endpoint, authToken, false, false) {
					policyMutated = true
					restorePolicyAfter = true
					curPolicyAsyncWarmup = false
					curPolicyLocalFast = false
				}
			} else if !curPolicyVerified {
				if updateProxyRuntimePolicy(client, o.endpoint, authToken, false, false) {
					policyMutated = true
					curPolicyVerified = true
					curPolicyAsyncWarmup = false
					curPolicyLocalFast = false
				}
			}
		} else if arm == "D" && curPolicyVerified && !curPolicyLocalFast {
			prevAsyncForRestore = curPolicyAsyncWarmup
			prevLocalForRestore = curPolicyLocalFast
			if updateProxyRuntimePolicy(client, o.endpoint, authToken, true, true) {
				policyMutated = true
				restorePolicyAfter = true
				curPolicyAsyncWarmup = true
				curPolicyLocalFast = true
			}
		}
		if curPolicyVerified {
			contract.PolicyAsyncWarmup = boolPtr(curPolicyAsyncWarmup)
			contract.PolicyLocalFastPath = boolPtr(curPolicyLocalFast)
		}

		beforeArmHealth, hasBeforeArmHealth := fetchProxyE2EHealth(client, o.endpoint)
		beforeLedgerEntries, hasBeforeLedger := fetchProxyRecentLedgerEntries(client, o.endpoint, authToken)

		armObsList := make([]BenchmarkArmObservation, len(cases))
		evalCaseForArm := func(idx int) {
			pc := prepared[idx]
			c := pc.c
			armObs := BenchmarkArmObservation{
				Arm:             arm,
				ArmName:         BenchmarkArmNames[arm],
				OriginalTokens:  pc.origTokens,
				EffectiveTokens: pc.origTokens,
				TokenBasis:      "local_tokenizer",
				ProxyProtocol:   pc.proto,
				ProxyPath:       pc.proxyPath,
				Streamed:        o.stream,
			}
			if pc.marshalErr != nil {
				armObs.Error = "marshal_payload_failed"
				armObsList[idx] = armObs
				return
			}
			if !reserveRequest() {
				skippedBudget.Add(1)
				armObs.SkippedByBudget = true
				armObsList[idx] = armObs
				return
			}

			targetURL := strings.TrimRight(o.endpoint, "/") + pc.proxyPath
			req, reqBuildErr := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(pc.rawBody))
			if reqBuildErr != nil {
				armObs.Error = "request_build_failed"
				armObsList[idx] = armObs
				return
			}
			req.Header.Set("Content-Type", "application/json")
			switch pc.proto {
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

			// Route each arm strictly under its own execution contract (A-P2-08).
			switch arm {
			case "A":
				req.Header.Set("X-Babel-Bypass", "true")
				armObs.StrategyDetail = "proxy_bypass_raw"
			case "B":
				if armProfileName != "" {
					req.Header.Set("X-Babel-Profile", armProfileName)
				}
				req.Header.Set("X-Babel-Skip-Cache-Control", "true")
				req.Header.Set("X-Babel-Compress-Tool-Results", "true")
				req.Header.Set("X-Babel-Tool-Result-Distill", "aggressive")
				req.Header.Set("X-Babel-Compress-Tool-Descriptions", "true")
			case "C":
				if armProfileName != "" {
					req.Header.Set("X-Babel-Profile", armProfileName)
				}
				if o.validationMode != "" {
					req.Header.Set("X-Babel-Validation-Mode", o.validationMode)
				}
				req.Header.Set("X-Babel-Compile-Budget", compileBudgetStr)
				req.Header.Set("X-Babel-Skip-Cache-Control", "true")
				req.Header.Set("X-Babel-Compress-Tool-Results", "false")
				req.Header.Set("X-Babel-Tool-Result-Distill", "off")
				req.Header.Set("X-Babel-Compress-Tool-Descriptions", "false")
			case "D":
				if armProfileName != "" {
					req.Header.Set("X-Babel-Profile", armProfileName)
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
				armObsList[idx] = armObs
				return
			}
			respRaw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
			_ = resp.Body.Close()
			roundtripMS := float64(time.Since(reqStart).Microseconds()) / 1000.0

			babelStatus := strings.TrimSpace(resp.Header.Get("X-Babel-Status"))
			armObs.ProxyStatus = babelStatus
			armObs.ProxyRequestID = strings.TrimSpace(resp.Header.Get("X-Babel-Request-Id"))
			if v, parseErr := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("X-Babel-Compile-Ms")), 64); parseErr == nil && v >= 0 {
				armObs.ExtraLatencyMS = v
			} else if arm != "A" {
				armObs.ExtraLatencyMS = roundtripMS
			}

			// A-P2-09: Read full-request token headers (NEVER mix adopted-block-subset
			// X-Babel-Original-Tokens with whole-request denominators!).
			hdrReqOrig, _ := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Babel-Request-Original-Tokens")))
			hdrReqSent, _ := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Babel-Request-Sent-Tokens")))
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
				armObsList[idx] = armObs
				return
			}

			parsed := parseProxyE2EResponse(pc.proto, resp.Header.Get("Content-Type"), respRaw)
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
				armObsList[idx] = armObs
				return
			}

			// Correlate per-request ledger record & model-call expenditure when X-Babel-Request-Id is present.
			var reqLedger proxyRequestLedgerLookup
			hasReqLedger := false
			if armObs.ProxyRequestID != "" {
				reqLedger, hasReqLedger = fetchProxyRequestLedger(client, o.endpoint, authToken, armObs.ProxyRequestID)
			}
			if hasReqLedger {
				armObs.CompilerInputTokens = int(reqLedger.CompilerInputTokens)
				armObs.CompilerOutputTokens = int(reqLedger.CompilerOutputTokens)
				armObs.ValidatorInputTokens = int(reqLedger.ValidatorInputTokens)
				armObs.ValidatorOutputTokens = int(reqLedger.ValidatorOutputTokens)
				armObs.ObservedCompilerCostUSD = reqLedger.CompilerCostUSD
				armObs.ObservedValidatorCostUSD = reqLedger.ValidatorCostUSD
				armObs.OperatingCostObserved = true
				if reqLedger.Entry != nil {
					if reqLedger.Entry.Strategy != "" {
						armObs.ObservedStrategy = reqLedger.Entry.Strategy
					}
					if reqLedger.Entry.CompressionSource != "" {
						armObs.ObservedCompressionSource = reqLedger.Entry.CompressionSource
					}
					if reqLedger.Entry.CacheHit {
						armObs.CacheHit = true
					}
					if hdrReqOrig <= 0 && reqLedger.Entry.OriginalTokens > 0 {
						hdrReqOrig = int(reqLedger.Entry.OriginalTokens)
					}
					if hdrReqSent <= 0 && reqLedger.Entry.SentTokens > 0 {
						hdrReqSent = int(reqLedger.Entry.SentTokens)
					}
				}
			}

			// Classify proxy adoption/fallback from real X-Babel-Status header & ledger entry.
			switch babelStatus {
			case "adopted", "local_fast", "cache_hit":
				armObs.Adopted = true
				armObs.StrategyDetail = "proxy_" + babelStatus
				if babelStatus == "cache_hit" {
					armObs.CacheHit = true
				}
			case "bypass":
				armObs.StrategyDetail = "proxy_bypass_raw"
				if armObs.ObservedStrategy == "" {
					armObs.ObservedStrategy = "bypass"
				}
			case "budget_timeout", "validation_failed", "circuit_open":
				armObs.Fallback = true
				armObs.FallbackReason = babelStatus
				armObs.StrategyDetail = "proxy_" + babelStatus
				if armObs.ObservedStrategy == "" {
					armObs.ObservedStrategy = babelStatus
				}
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
			if armObs.ObservedStrategy == "" {
				if babelStatus != "" {
					armObs.ObservedStrategy = babelStatus
				} else if armObs.StrategyDetail != "" {
					armObs.ObservedStrategy = armObs.StrategyDetail
				}
			}

			// A-P2-09: Align token accounting strictly on a consistent full-request basis across arms.
			if parsed.promptTokens > 0 {
				if arm == "A" {
					armObs.OriginalTokens = parsed.promptTokens
					armObs.EffectiveTokens = parsed.promptTokens
					armObs.SavedTokens = 0
					armObs.TokenBasis = "provider"
				} else if armA, hasA := results[idx].Arms["A"]; hasA && isCompletedArmObservation(armA, true) && armA.TokenBasis == "provider" && armA.OriginalTokens > 0 {
					armObs.OriginalTokens = armA.OriginalTokens
					armObs.EffectiveTokens = parsed.promptTokens
					armObs.SavedTokens = armObs.OriginalTokens - armObs.EffectiveTokens
					armObs.TokenBasis = "provider"
				} else if hdrReqOrig > 0 {
					sent := hdrReqSent
					if sent <= 0 {
						if armObs.Adopted && hdrSaved >= 0 && hdrSaved <= hdrReqOrig {
							sent = hdrReqOrig - hdrSaved
						} else {
							sent = hdrReqOrig
						}
					}
					armObs.OriginalTokens = hdrReqOrig
					armObs.EffectiveTokens = sent
					armObs.SavedTokens = hdrReqOrig - sent
					armObs.TokenBasis = "proxy_request_tokens"
				} else {
					armObs.OriginalTokens = parsed.promptTokens
					if armObs.Adopted && hdrSaved > 0 {
						armObs.OriginalTokens = parsed.promptTokens + hdrSaved
					}
					armObs.EffectiveTokens = parsed.promptTokens
					armObs.SavedTokens = armObs.OriginalTokens - armObs.EffectiveTokens
					armObs.TokenBasis = "provider"
				}
			} else if hdrReqOrig > 0 {
				sent := hdrReqSent
				if sent <= 0 {
					if arm != "A" && armObs.Adopted && hdrSaved >= 0 && hdrSaved <= hdrReqOrig {
						sent = hdrReqOrig - hdrSaved
					} else {
						sent = hdrReqOrig
					}
				}
				armObs.OriginalTokens = hdrReqOrig
				armObs.EffectiveTokens = sent
				armObs.SavedTokens = hdrReqOrig - sent
				armObs.TokenBasis = "proxy_request_tokens"
			} else {
				// Neither provider usage nor full-request proxy token headers were present:
				// keep full-request local tokenizer denominator; NEVER substitute adopted-block X-Babel-Original-Tokens.
				armObs.OriginalTokens = pc.origTokens
				if arm != "A" && armObs.Adopted && hdrSaved > 0 && hdrSaved < pc.origTokens {
					armObs.EffectiveTokens = pc.origTokens - hdrSaved
					armObs.SavedTokens = hdrSaved
				} else {
					armObs.EffectiveTokens = pc.origTokens
					armObs.SavedTokens = 0
				}
				armObs.TokenBasis = "local_tokenizer"
			}

			// Grade honestly: when proxy bypassed or kept original unchanged, we know the exact
			// prompt forwarded was origPrompt; when proxy rewrote internally, never fabricate
			// prompt-level literal/numeric preservation without direct observation.
			if arm == "A" || !armObs.Adopted {
				armObs.Grade = GradeBenchmarkResponseLiveWithPrompt(c, pc.origPrompt, parsed.text, parsed.toolCalls)
			} else {
				armObs.Grade = GradeBenchmarkResponseLive(c, parsed.text, parsed.toolCalls)
			}

			armObsList[idx] = armObs
		}

		if o.concurrency <= 1 || len(cases) <= 1 {
			for i := range cases {
				evalCaseForArm(i)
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
						evalCaseForArm(idx)
					}
				}()
			}
			wg.Wait()
		}

		// Establish explicit warmup-drain boundary at end of arm before capturing telemetry deltas.
		armAsyncActive := curPolicyAsyncWarmup && arm != "A" && arm != "B"
		drained, drainMethod, afterArmHealth, hasAfterArmHealth := drainProxyWarmupQueue(client, o.endpoint, armAsyncActive, minDuration(30*time.Second, o.timeout))
		contract.WarmupDrained = drained
		contract.WarmupDrainMethod = drainMethod

		// Restore server runtime policy immediately after completing a temporarily adjusted arm.
		if restorePolicyAfter {
			_ = updateProxyRuntimePolicy(client, o.endpoint, authToken, prevAsyncForRestore, prevLocalForRestore)
		}

		// Pre-R3 fallback: if X-Babel-Request-Id header was absent, diff new /api/ledger recent_entries
		// to recover exact production strategy names (local_fast / tool_distill / llm_compile / cache_hit).
		var newLedgerStrategies []string
		if hasBeforeLedger {
			if afterLedgerEntries, okAfterLedger := fetchProxyRecentLedgerEntries(client, o.endpoint, authToken); okAfterLedger {
				for reqID, entry := range afterLedgerEntries {
					if _, existed := beforeLedgerEntries[reqID]; existed {
						continue
					}
					if entry != nil && entry.Strategy != "" && entry.Outcome != "upstream_error" && entry.Outcome != "canceled" {
						newLedgerStrategies = append(newLedgerStrategies, entry.Strategy)
					}
				}
				sort.Strings(newLedgerStrategies)
			}
		}

		completedIdx := make([]int, 0, len(cases))
		correlatedCount := 0
		var sumReqCompIn, sumReqCompOut, sumReqValIn, sumReqValOut int64
		var sumReqCompUSD, sumReqValUSD float64
		for i := range armObsList {
			if isCompletedArmObservation(armObsList[i], true) {
				completedIdx = append(completedIdx, i)
				if armObsList[i].OperatingCostObserved {
					correlatedCount++
					sumReqCompIn += int64(armObsList[i].CompilerInputTokens)
					sumReqCompOut += int64(armObsList[i].CompilerOutputTokens)
					sumReqValIn += int64(armObsList[i].ValidatorInputTokens)
					sumReqValOut += int64(armObsList[i].ValidatorOutputTokens)
					sumReqCompUSD += armObsList[i].ObservedCompilerCostUSD
					sumReqValUSD += armObsList[i].ObservedValidatorCostUSD
				}
			}
		}

		// If per-request ledger correlation wasn't available (pre-R3 server without X-Babel-Request-Id),
		// attach observed strategy names from new ledger entries when counts match cleanly.
		if correlatedCount == 0 && len(newLedgerStrategies) > 0 && len(newLedgerStrategies) == len(completedIdx) {
			for k, idx := range completedIdx {
				armObsList[idx].ObservedStrategy = newLedgerStrategies[k]
				if newLedgerStrategies[k] == "cache_hit" {
					armObsList[idx].CacheHit = true
				}
			}
		}

		hasArmHealthDelta := hasBeforeArmHealth && hasAfterArmHealth && beforeArmHealth.HasROI && afterArmHealth.HasROI && drained
		var deltaCompIn, deltaCompOut, deltaValIn, deltaValOut int64
		var deltaCompUSD, deltaValUSD float64
		if hasArmHealthDelta {
			deltaCompIn = maxInt64(0, afterArmHealth.PureCompilerInTokens-beforeArmHealth.PureCompilerInTokens)
			deltaCompOut = maxInt64(0, afterArmHealth.PureCompilerOutTokens-beforeArmHealth.PureCompilerOutTokens)
			deltaValIn = maxInt64(0, afterArmHealth.ValidatorInTokens-beforeArmHealth.ValidatorInTokens)
			deltaValOut = maxInt64(0, afterArmHealth.ValidatorOutTokens-beforeArmHealth.ValidatorOutTokens)
			if afterArmHealth.PricingConfigured {
				deltaCompUSD = maxFloat64(0, afterArmHealth.CompilerCostUSD-beforeArmHealth.CompilerCostUSD)
				deltaValUSD = maxFloat64(0, afterArmHealth.ValidatorCostUSD-beforeArmHealth.ValidatorCostUSD)
			}
		}

		// Reconcile per-request and per-arm Babel operating expenditure (A-P2-09).
		switch {
		case len(completedIdx) > 0 && correlatedCount == len(completedIdx) && hasArmHealthDelta:
			contract.OperatingCostObserved = true
			contract.OperatingCostSource = "request_ledger+healthz_delta"
			// Capture residual async warmup / background expenditure incurred by this arm
			// and include it in arm & paired totals so no operating cost is dropped.
			resCompIn := maxInt64(0, deltaCompIn-sumReqCompIn)
			resCompOut := maxInt64(0, deltaCompOut-sumReqCompOut)
			resValIn := maxInt64(0, deltaValIn-sumReqValIn)
			resValOut := maxInt64(0, deltaValOut-sumReqValOut)
			resCompUSD := maxFloat64(0, deltaCompUSD-sumReqCompUSD)
			resValUSD := maxFloat64(0, deltaValUSD-sumReqValUSD)
			if resCompIn > 0 || resCompOut > 0 || resValIn > 0 || resValOut > 0 || resCompUSD > 0 || resValUSD > 0 {
				var asyncUSD float64
				if resCompUSD > 0 || resValUSD > 0 {
					asyncUSD = resCompUSD + resValUSD
				} else {
					asyncUSD = (float64(resCompIn)*o.pricing.CompilerInputUSDPer1M + float64(resCompOut)*o.pricing.CompilerOutputUSDPer1M +
						float64(resValIn)*o.pricing.ValidatorInputUSDPer1M + float64(resValOut)*o.pricing.ValidatorOutputUSDPer1M) / 1e6
				}
				armAsyncMeta[arm] = armAsyncWarmupMeta{
					compIn:  resCompIn,
					compOut: resCompOut,
					valIn:   resValIn,
					valOut:  resValOut,
					costUSD: roundUSD(asyncUSD),
				}
				n := len(completedIdx)
				for k, idx := range completedIdx {
					armObsList[idx].CompilerInputTokens += distributeInt64(resCompIn, n, k)
					armObsList[idx].CompilerOutputTokens += distributeInt64(resCompOut, n, k)
					armObsList[idx].ValidatorInputTokens += distributeInt64(resValIn, n, k)
					armObsList[idx].ValidatorOutputTokens += distributeInt64(resValOut, n, k)
					if resCompUSD > 0 {
						armObsList[idx].ObservedCompilerCostUSD += resCompUSD / float64(n)
					}
					if resValUSD > 0 {
						armObsList[idx].ObservedValidatorCostUSD += resValUSD / float64(n)
					}
				}
			}

		case len(completedIdx) > 0 && correlatedCount == len(completedIdx) && !armAsyncActive:
			contract.OperatingCostObserved = true
			contract.OperatingCostSource = "request_ledger"

		case hasArmHealthDelta:
			contract.OperatingCostObserved = true
			contract.OperatingCostSource = "healthz_delta"
			n := len(completedIdx)
			if n > 0 {
				for k, idx := range completedIdx {
					armObsList[idx].CompilerInputTokens = distributeInt64(deltaCompIn, n, k)
					armObsList[idx].CompilerOutputTokens = distributeInt64(deltaCompOut, n, k)
					armObsList[idx].ValidatorInputTokens = distributeInt64(deltaValIn, n, k)
					armObsList[idx].ValidatorOutputTokens = distributeInt64(deltaValOut, n, k)
					if deltaCompUSD > 0 {
						armObsList[idx].ObservedCompilerCostUSD = deltaCompUSD / float64(n)
					}
					if deltaValUSD > 0 {
						armObsList[idx].ObservedValidatorCostUSD = deltaValUSD / float64(n)
					}
					armObsList[idx].OperatingCostObserved = true
				}
			}

		default:
			contract.OperatingCostObserved = false
			if correlatedCount == len(completedIdx) && len(completedIdx) > 0 && armAsyncActive {
				contract.OperatingCostSource = "request_ledger_without_warmup_drain"
			} else {
				contract.OperatingCostSource = "unavailable"
			}
			for _, idx := range completedIdx {
				armObsList[idx].OperatingCostObserved = false
			}
		}

		// Collect arm strategy distribution & totals for contract verification (A-P2-08).
		obsDist := make(map[string]int)
		var armTotalCompTok, armTotalValTok int64
		for _, idx := range completedIdx {
			ao := armObsList[idx]
			armTotalCompTok += int64(ao.CompilerInputTokens + ao.CompilerOutputTokens)
			armTotalValTok += int64(ao.ValidatorInputTokens + ao.ValidatorOutputTokens)
			strat := strings.TrimSpace(ao.ObservedStrategy)
			if strat == "" {
				strat = strings.TrimSpace(ao.StrategyDetail)
			}
			if strat != "" {
				obsDist[strat]++
			}
		}
		// Fallback strategy evidence when ledger recent_entries had entries not mapped 1:1.
		if len(obsDist) == 0 && len(newLedgerStrategies) > 0 {
			for _, st := range newLedgerStrategies {
				obsDist[st]++
			}
		}
		if len(obsDist) > 0 {
			contract.ObservedStrategyDistribution = obsDist
		}

		// Evaluate arm execution contract rigorously (A-P2-08).
		var violations []string
		switch arm {
		case "A":
			if len(completedIdx) == 0 {
				violations = append(violations, "no completed observations in Arm A")
			}
			for _, idx := range completedIdx {
				ao := armObsList[idx]
				if ao.ProxyStatus != "" && ao.ProxyStatus != "bypass" {
					violations = append(violations, fmt.Sprintf("expected bypass status in Arm A, got %q", ao.ProxyStatus))
					break
				}
			}
			if armTotalCompTok+armTotalValTok > 0 {
				violations = append(violations, fmt.Sprintf("Arm A raw baseline incurred %d compiler + %d validator tokens", armTotalCompTok, armTotalValTok))
			}

		case "B":
			if armProfileName == "" {
				violations = append(violations, "missing dedicated --local-profile (Arm B never reuses Arm C/D profile)")
			} else {
				if hasArmCorD && armProfileName == armCDProfile {
					violations = append(violations, fmt.Sprintf("--local-profile %q duplicates Arm C/D --profile", armProfileName))
				}
				if !armProfileFound {
					violations = append(violations, fmt.Sprintf("profile %q not confirmed via Babel /api/config or /healthz", armProfileName))
				} else if armProfileInfo.StrategyPreset != "local_only" {
					violations = append(violations, fmt.Sprintf("profile %q has strategy_preset=%q, require local_only", armProfileName, armProfileInfo.StrategyPreset))
				}
			}
			if !contract.OperatingCostObserved {
				violations = append(violations, "Babel operating telemetry unavailable to verify zero LLM calls in Arm B")
			} else if armTotalCompTok+armTotalValTok > 0 {
				violations = append(violations, fmt.Sprintf("Arm B local_only incurred %d compiler + %d validator LLM tokens", armTotalCompTok, armTotalValTok))
			}
			for strat := range obsDist {
				if isLLMOrCacheStrategyName(strat) {
					violations = append(violations, fmt.Sprintf("Arm B local_only observed non-local strategy %q", strat))
					break
				}
			}
			if len(completedIdx) == 0 {
				violations = append(violations, "no completed observations in Arm B")
			}

		case "C":
			if armProfileName == "" {
				violations = append(violations, "missing compiler-configured --profile for Arm C llm_compile_verify")
			} else {
				if hasArmB && strings.TrimSpace(o.localProfile) != "" && armProfileName == strings.TrimSpace(o.localProfile) {
					violations = append(violations, fmt.Sprintf("Arm C profile %q duplicates Arm B --local-profile", armProfileName))
				}
				if !armProfileFound {
					violations = append(violations, fmt.Sprintf("profile %q not confirmed via Babel /api/config or /healthz", armProfileName))
				} else {
					if armProfileInfo.StrategyPreset == "local_only" {
						violations = append(violations, fmt.Sprintf("profile %q uses strategy_preset=local_only instead of llm_compile_verify", armProfileName))
					}
					if !armProfileInfo.CompilerConfigured {
						violations = append(violations, fmt.Sprintf("profile %q has no compiler model configured", armProfileName))
					}
				}
			}
			if !curPolicyVerified || curPolicyAsyncWarmup || curPolicyLocalFast {
				violations = append(violations, fmt.Sprintf("sync llm_compile_verify policy not established (verified=%t async_warmup=%t local_fast_path=%t)", curPolicyVerified, curPolicyAsyncWarmup, curPolicyLocalFast))
			}
			for strat := range obsDist {
				if isLocalStrategyName(strat) {
					violations = append(violations, fmt.Sprintf("Arm C llm_compile_verify observed local-only strategy %q", strat))
					break
				}
			}
			sawLLMStrat := false
			for strat := range obsDist {
				if isLLMStrategyName(strat) {
					sawLLMStrat = true
					break
				}
			}
			if len(completedIdx) == 0 {
				violations = append(violations, "no completed observations in Arm C")
			} else if armTotalCompTok == 0 && !sawLLMStrat {
				violations = append(violations, "Arm C did not execute sync LLM compilation/verification (0 compiler tokens and no llm_compile strategy observed)")
			}

		case "D":
			if armProfileName == "" {
				violations = append(violations, "missing compiler-configured --profile for Arm D balanced/full_auto")
			} else {
				if hasArmB && strings.TrimSpace(o.localProfile) != "" && armProfileName == strings.TrimSpace(o.localProfile) {
					violations = append(violations, fmt.Sprintf("Arm D profile %q duplicates Arm B --local-profile", armProfileName))
				}
				if !armProfileFound {
					violations = append(violations, fmt.Sprintf("profile %q not confirmed via Babel /api/config or /healthz", armProfileName))
				} else {
					if armProfileInfo.StrategyPreset == "local_only" {
						violations = append(violations, fmt.Sprintf("profile %q uses strategy_preset=local_only instead of balanced/full_auto", armProfileName))
					}
					if !armProfileInfo.CompilerConfigured {
						violations = append(violations, fmt.Sprintf("profile %q has no compiler model configured for balanced/full_auto", armProfileName))
					}
				}
			}
			if !curPolicyVerified || !curPolicyLocalFast {
				violations = append(violations, fmt.Sprintf("balanced/full_auto runtime policy not established (verified=%t local_fast_path=%t)", curPolicyVerified, curPolicyLocalFast))
			}
			if len(completedIdx) == 0 {
				violations = append(violations, "no completed observations in Arm D")
			}
		}

		if len(violations) == 0 {
			contract.ContractSatisfied = true
			contract.Comparable = true
			contract.ComparabilityStatus = "comparable"
		} else {
			contract.ContractSatisfied = false
			contract.Comparable = false
			contract.ComparabilityStatus = "non_comparable"
			contract.NonComparableReason = strings.Join(violations, "; ")
		}
		armContracts[arm] = contract

		for i := range cases {
			results[i].Arms[arm] = armObsList[i]
		}
	}

	afterAllHealth, hasAfterAllHealth := fetchProxyE2EHealth(client, o.endpoint)
	var healthDelta Record
	if hasBeforeAllHealth && hasAfterAllHealth {
		healthDelta = Record{
			"requests_total":               afterAllHealth.RequestsTotal - beforeAllHealth.RequestsTotal,
			"adopted_total":                afterAllHealth.AdoptedTotal - beforeAllHealth.AdoptedTotal,
			"adopted_saved_tokens_total":   afterAllHealth.AdoptedSavedTokensTotal - beforeAllHealth.AdoptedSavedTokensTotal,
			"tool_result_compacted_total":  afterAllHealth.ToolResultCompactedTotal - beforeAllHealth.ToolResultCompactedTotal,
			"tool_result_distilled_total":  afterAllHealth.ToolResultDistilledTotal - beforeAllHealth.ToolResultDistilledTotal,
			"cache_hit_total":              afterAllHealth.CacheHitTotal - beforeAllHealth.CacheHitTotal,
			"cache_prefix_protected_total": afterAllHealth.CachePrefixProtected - beforeAllHealth.CachePrefixProtected,
			"compiler_total_tokens":        afterAllHealth.CompilerTotalTokens - beforeAllHealth.CompilerTotalTokens,
			"net_saved_tokens":             afterAllHealth.NetSavedTokens - beforeAllHealth.NetSavedTokens,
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
		"Live proxy-e2e A/B/C/D evaluation routed directly through Babel transparent proxy endpoints (/v1/chat/completions, /v1/messages, /v1/responses) in isolated arm phases with explicit warmup-drain boundaries, per-request/per-arm Babel model expenditure correlation, full-request token accounting, and per-arm execution contract verification.",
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

	// Apply per-arm contract verification, async warmup breakdown, and operating-cost
	// observability onto arm metrics, scenario breakdowns, and PairedAD (A-P2-08 & A-P2-09).
	allOperatingObserved := true
	applyArmContractToMetrics := func(m *BenchmarkArmMetrics, c ProxyE2EArmContract, applyAsync bool) {
		m.ContractSatisfied = c.ContractSatisfied
		m.Comparable = c.Comparable
		m.ComparabilityStatus = c.ComparabilityStatus
		m.NonComparableReason = c.NonComparableReason
		if len(c.ObservedStrategyDistribution) > 0 && len(m.ObservedStrategyDistribution) == 0 {
			dist := make(map[string]int, len(c.ObservedStrategyDistribution))
			for k, v := range c.ObservedStrategyDistribution {
				dist[k] = v
			}
			m.ObservedStrategyDistribution = dist
		}
		if applyAsync {
			if am, ok := armAsyncMeta[c.Arm]; ok {
				m.AsyncWarmupCompilerInputTokens = am.compIn
				m.AsyncWarmupCompilerOutputTokens = am.compOut
				m.AsyncWarmupValidatorInputTokens = am.valIn
				m.AsyncWarmupValidatorOutputTokens = am.valOut
				m.AsyncWarmupOperatingCostUSD = am.costUSD
			}
		}
		m.OperatingCostObserved = c.OperatingCostObserved
		if !c.OperatingCostObserved {
			m.GrossUpstreamSavingsOnly = true
			// Never present upstream-only reduction as net savings when operating spend is unobserved (ACC-19).
			m.NetCostUSD = 0
			m.NetCostDeltaUSD = 0
			m.NetSavingsUSD = 0
			m.NetSavingsRate = 0
		}
	}

	for _, arm := range arms {
		c := armContracts[arm]
		if !c.OperatingCostObserved {
			allOperatingObserved = false
		}
		if m, ok := summary.Arms[arm]; ok {
			applyArmContractToMetrics(&m, c, true)
			summary.Arms[arm] = m
		}
		for i := range summary.ByScenario {
			if m, ok := summary.ByScenario[i].Arms[arm]; ok {
				applyArmContractToMetrics(&m, c, false)
				summary.ByScenario[i].Arms[arm] = m
			}
		}
	}

	if summary.PairedAD != nil {
		cD, hasD := armContracts["D"]
		if hasD && !cD.OperatingCostObserved {
			summary.PairedAD.OperatingCostObserved = false
			summary.PairedAD.GrossUpstreamSavingsOnly = true
			summary.PairedAD.NetCostDeltaUSD = 0
			summary.PairedAD.NetSavingsUSD = 0
		}
	}

	summary.ProxyE2E = &BenchmarkProxyE2ESummary{
		ProtocolsRouted:          protocolsRouted,
		StreamRequested:          o.stream,
		StreamResponses:          int(streamResponses.Load()),
		ToolHistoryCases:         toolHistoryCases,
		OperatingCostObserved:    allOperatingObserved,
		GrossUpstreamSavingsOnly: !allOperatingObserved,
		ArmContracts:             armContracts,
		HealthzDelta:             healthDelta,
	}

	if err := enc.Encode(summary); err != nil {
		return BenchmarkRunSummary{}, err
	}
	return summary, nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func maxFloat64(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
