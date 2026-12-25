package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	maxStreamBufferBytes  = 4 * 1024 * 1024 // 4 MiB hard cap on line, pending, and cumulative content buffers
	maxStreamTrackedTools = 256             // max distinct tracked tool indices per stream
)

type streamEventKind int

const (
	streamEventNone streamEventKind = iota
	streamEventTextDelta
	streamEventThinkingDelta
	streamEventToolCallStart
	streamEventToolCallDelta
	streamEventToolCallComplete
	streamEventUsage
	streamEventFinish
	streamEventError
)

type streamEvent struct {
	Kind       streamEventKind
	Text       string
	Thinking   string
	ToolIndex  int
	ToolID     string
	ToolName   string
	ToolArgs   string
	StopReason string
	Usage      *CanonicalUsage
	ErrorMsg   string
}

type streamToolState struct {
	id   string
	name string
	args strings.Builder
	// Responses-specific tracking
	itemID      string
	outputIndex int
	started     bool
	closed      bool
}

// StreamTranslator is a real-time stateful SSE/NDJSON translator that decodes
// upstream stream chunks in srcProto ("openai" | "anthropic" | "gemini") and
// emits valid downstream SSE events in dstProto ("anthropic" | "openai" | "gemini" | "responses").
type StreamTranslator struct {
	srcProto Kind
	dstProto Kind
	model    string
	respID   string
	created  int64

	// Line / SSE framing buffers
	lineBuf       []byte
	currentEvent  string
	pendingData   []byte
	bufferedBytes int

	// Upstream parser state
	sawEvents       bool
	sawContentData  bool
	sawTerminal     bool
	hasError        bool
	errMessage      string
	pendingStop     string
	usage           CanonicalUsage
	sawUsage        bool
	nextToolIdx     int
	sawToolCall     bool
	openAIToolsSeen map[int]*streamToolState // keyed by OpenAI tool_calls[].index
	anthBlockToTool map[int]int              // Anthropic block index -> logical tool index
	geminiHasFinish bool

	// Downstream emitter state
	started  bool
	finished bool

	// Anthropic emitter state
	anthBlockOpen  bool
	anthBlockIdx   int
	anthBlockType  string // "thinking" | "text" | "tool_use"
	anthActiveTool int
	anthNextBlock  int
	anthToolQueue  []int
	anthTools      map[int]*streamToolState

	// OpenAI emitter state
	openAISentRole    bool
	openAIToolOrder   []int
	openAIToolHasArgs map[int]bool

	// Gemini emitter state (buffers incremental tool args into full functionCall objects)
	geminiToolOrder []int
	geminiTools     map[int]*streamToolState

	// Responses emitter state
	respNextOutIdx  int
	respActiveKind  string // "" | "reasoning" | "message"
	respActiveIdx   int
	respActiveItem  string
	respActiveText  strings.Builder
	respActiveThink strings.Builder
	respToolOrder   []int
	respTools       map[int]*streamToolState
	respOutputItems []any
}

// NewStreamTranslator creates a streaming translator converting upstream SSE chunks
// in srcProto ("openai", "anthropic", or "gemini") to downstream SSE events in
// dstProto ("anthropic", "openai", "gemini", or "responses").
func NewStreamTranslator(srcProto, dstProto, model string) (*StreamTranslator, error) {
	src := NormalizeKind(srcProto)
	dst := NormalizeKind(dstProto)
	switch src {
	case KindOpenAI, KindAnthropic, KindGemini:
	default:
		return nil, fmt.Errorf("unsupported stream source protocol %q", srcProto)
	}
	switch dst {
	case KindAnthropic, KindOpenAI, KindGemini, KindResponses:
	default:
		return nil, fmt.Errorf("unsupported stream destination protocol %q", dstProto)
	}
	now := time.Now()
	return &StreamTranslator{
		srcProto:          src,
		dstProto:          dst,
		model:             strings.TrimSpace(model),
		created:           now.Unix(),
		openAIToolsSeen:   make(map[int]*streamToolState),
		anthBlockToTool:   make(map[int]int),
		anthTools:         make(map[int]*streamToolState),
		openAIToolHasArgs: make(map[int]bool),
		geminiTools:       make(map[int]*streamToolState),
		respTools:         make(map[int]*streamToolState),
	}, nil
}

// Usage returns the latest exact token usage captured from the upstream stream.
func (t *StreamTranslator) Usage() CanonicalUsage {
	if t == nil {
		return CanonicalUsage{}
	}
	return normalizeCanonicalUsage(t.usage)
}

// ProtocolUsage returns the captured upstream usage as a protocol.Usage struct.
func (t *StreamTranslator) ProtocolUsage() Usage {
	return t.Usage().ToProtocolUsage()
}

// HasError reports whether an in-band upstream SSE error event was observed.
func (t *StreamTranslator) HasError() bool { return t != nil && t.hasError }

// ErrMessage returns the upstream error text when HasError is true.
func (t *StreamTranslator) ErrMessage() string {
	if t == nil {
		return ""
	}
	return t.errMessage
}

// SawEvents reports whether at least one upstream SSE/NDJSON event was processed.
func (t *StreamTranslator) SawEvents() bool { return t != nil && t.sawEvents }

// SawContentData reports whether non-empty upstream content/tool/thinking data arrived.
func (t *StreamTranslator) SawContentData() bool { return t != nil && t.sawContentData }

// IsComplete reports whether the upstream stream terminated cleanly with a protocol end marker.
func (t *StreamTranslator) IsComplete() bool {
	if t == nil || t.hasError {
		return false
	}
	return t.sawTerminal
}

func (t *StreamTranslator) failLimit(msg string) error {
	t.hasError = true
	t.errMessage = msg
	return fmt.Errorf("%s", msg)
}

func (t *StreamTranslator) reserveBufferBytes(n int) error {
	if n <= 0 {
		return nil
	}
	if n > maxStreamBufferBytes-t.bufferedBytes {
		return t.failLimit(fmt.Sprintf("stream content buffer exceeded %d bytes limit", maxStreamBufferBytes))
	}
	t.bufferedBytes += n
	return nil
}

func validJSONPayload(raw []byte, allowTrailingComma bool) ([]byte, bool) {
	if json.Valid(raw) {
		return raw, true
	}
	if allowTrailingComma {
		cand := bytes.TrimSpace(raw)
		if len(cand) > 0 && cand[len(cand)-1] == ',' {
			cand = cand[:len(cand)-1]
			if json.Valid(cand) {
				return cand, true
			}
		}
	}
	return nil, false
}

func (t *StreamTranslator) resetPendingData() {
	if cap(t.pendingData) > 64*1024 {
		t.pendingData = nil
	} else {
		t.pendingData = t.pendingData[:0]
	}
}

// Feed consumes an arbitrary chunk of upstream SSE/NDJSON bytes (safe across split
// lines or multi-byte UTF-8 boundaries) and returns all emitted downstream SSE bytes.
func (t *StreamTranslator) Feed(chunk []byte) ([]byte, error) {
	if t == nil || len(chunk) == 0 {
		return nil, nil
	}
	var out bytes.Buffer
	for len(chunk) > 0 {
		nl := bytes.IndexByte(chunk, '\n')
		if nl < 0 {
			if len(t.lineBuf)+len(chunk) > maxStreamBufferBytes {
				t.lineBuf = nil
				return out.Bytes(), t.failLimit(fmt.Sprintf("stream line buffer exceeded %d bytes limit", maxStreamBufferBytes))
			}
			t.lineBuf = append(t.lineBuf, chunk...)
			break
		}
		if len(t.lineBuf)+nl > maxStreamBufferBytes {
			t.lineBuf = nil
			return out.Bytes(), t.failLimit(fmt.Sprintf("stream line buffer exceeded %d bytes limit", maxStreamBufferBytes))
		}
		var line string
		if len(t.lineBuf) > 0 {
			t.lineBuf = append(t.lineBuf, chunk[:nl]...)
			line = string(t.lineBuf)
			t.lineBuf = t.lineBuf[:0]
		} else {
			line = string(chunk[:nl])
		}
		chunk = chunk[nl+1:]
		emitted, err := t.FeedLine(line)
		if len(emitted) > 0 {
			out.Write(emitted)
		}
		if err != nil {
			return out.Bytes(), err
		}
	}
	if len(t.lineBuf) == 0 {
		if cap(t.lineBuf) > 64*1024 {
			t.lineBuf = nil
		}
	} else if cap(t.lineBuf) > 64*1024 && len(t.lineBuf)*4 < cap(t.lineBuf) {
		compacted := make([]byte, len(t.lineBuf))
		copy(compacted, t.lineBuf)
		t.lineBuf = compacted
	}
	return out.Bytes(), nil
}

// FeedLine processes a single upstream SSE/NDJSON line (with or without trailing \r\n)
// and emits any resulting downstream SSE events immediately.
func (t *StreamTranslator) FeedLine(rawLine string) ([]byte, error) {
	if t == nil {
		return nil, nil
	}
	if len(rawLine) > maxStreamBufferBytes {
		return nil, t.failLimit(fmt.Sprintf("stream line buffer exceeded %d bytes limit", maxStreamBufferBytes))
	}
	line := strings.TrimRight(rawLine, "\r\n")
	trimmed := strings.TrimSpace(line)

	// Blank line ends an SSE event block.
	if trimmed == "" {
		if len(t.pendingData) > 0 {
			payload := append([]byte(nil), t.pendingData...)
			evName := t.currentEvent
			t.resetPendingData()
			t.currentEvent = ""
			if cand, ok := validJSONPayload(payload, true); ok {
				payload = cand
			}
			return t.dispatchPayload(evName, payload)
		}
		t.currentEvent = ""
		return nil, nil
	}

	// SSE comment or framing-only fields.
	if strings.HasPrefix(trimmed, ":") || strings.HasPrefix(trimmed, "id:") || strings.HasPrefix(trimmed, "retry:") {
		return nil, nil
	}
	// JSON array framing characters occasionally produced by Gemini streaming without ?alt=sse.
	if len(t.pendingData) == 0 && (trimmed == "[" || trimmed == "]" || trimmed == ",") {
		return nil, nil
	}

	if strings.HasPrefix(trimmed, "event:") {
		t.currentEvent = strings.TrimSpace(trimmed[len("event:"):])
		return nil, nil
	}

	var dataPart []byte
	fromSSEData := false
	if strings.HasPrefix(trimmed, "data:") {
		fromSSEData = true
		dataPart = bytes.TrimSpace([]byte(trimmed[len("data:"):]))
	} else if strings.HasPrefix(trimmed, "{") || len(t.pendingData) > 0 {
		// NDJSON / multi-line JSON array element: keep verbatim so internal JSON commas are preserved.
		dataPart = []byte(trimmed)
	} else {
		return nil, nil
	}

	if len(t.pendingData) == 0 {
		if bytes.Equal(dataPart, []byte("[DONE]")) {
			evName := t.currentEvent
			t.currentEvent = ""
			return t.dispatchPayload(evName, dataPart)
		}
		if validPayload, ok := validJSONPayload(dataPart, !fromSSEData); ok {
			evName := t.currentEvent
			t.currentEvent = ""
			return t.dispatchPayload(evName, validPayload)
		}
		if len(dataPart) > maxStreamBufferBytes {
			return nil, t.failLimit(fmt.Sprintf("stream pending data exceeded %d bytes limit", maxStreamBufferBytes))
		}
		t.pendingData = append(t.pendingData[:0], dataPart...)
		return nil, nil
	}

	if len(t.pendingData)+1+len(dataPart) > maxStreamBufferBytes {
		t.pendingData = nil
		return nil, t.failLimit(fmt.Sprintf("stream pending data exceeded %d bytes limit", maxStreamBufferBytes))
	}
	t.pendingData = append(t.pendingData, '\n')
	t.pendingData = append(t.pendingData, dataPart...)
	if validPayload, ok := validJSONPayload(t.pendingData, !fromSSEData); ok {
		payload := append([]byte(nil), validPayload...)
		evName := t.currentEvent
		t.resetPendingData()
		t.currentEvent = ""
		return t.dispatchPayload(evName, payload)
	}
	return nil, nil
}

// Flush drains any remaining buffered line/event and emits terminal downstream SSE
// events ONLY if the upstream stream reached a genuine protocol terminal marker.
// Safe to call multiple times.
func (t *StreamTranslator) Flush() ([]byte, error) {
	if t == nil {
		return nil, nil
	}
	var out bytes.Buffer
	if len(t.lineBuf) > 0 {
		rem := string(t.lineBuf)
		t.lineBuf = nil
		b, err := t.FeedLine(rem)
		if len(b) > 0 {
			out.Write(b)
		}
		if err != nil {
			return out.Bytes(), err
		}
	}
	if len(t.pendingData) > 0 {
		payload := append([]byte(nil), t.pendingData...)
		evName := t.currentEvent
		t.pendingData = nil
		t.currentEvent = ""
		if cand, ok := validJSONPayload(payload, true); ok {
			payload = cand
		}
		b, err := t.dispatchPayload(evName, payload)
		if len(b) > 0 {
			out.Write(b)
		}
		if err != nil {
			return out.Bytes(), err
		}
	}
	if !t.finished && !t.hasError && t.sawTerminal {
		stop := t.effectiveStopReason()
		b, err := t.emitEvents([]streamEvent{{Kind: streamEventFinish, StopReason: stop}})
		if len(b) > 0 {
			out.Write(b)
		}
		if err != nil {
			return out.Bytes(), err
		}
	}
	return out.Bytes(), nil
}

func (t *StreamTranslator) effectiveStopReason() string {
	if t.pendingStop != "" {
		if t.sawToolCall && t.pendingStop == "end_turn" {
			return "tool_use"
		}
		return t.pendingStop
	}
	if t.sawToolCall {
		return "tool_use"
	}
	return "end_turn"
}

func (t *StreamTranslator) dispatchPayload(evName string, data []byte) ([]byte, error) {
	t.sawEvents = true
	var (
		events []streamEvent
		err    error
	)
	switch t.srcProto {
	case KindOpenAI:
		events, err = t.parseOpenAIEvent(evName, data)
	case KindAnthropic:
		events, err = t.parseAnthropicEvent(evName, data)
	case KindGemini:
		events, err = t.parseGeminiEvent(evName, data)
	}
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, nil
	}
	return t.emitEvents(events)
}

// ==================== Upstream Stream Parsers ====================

func (t *StreamTranslator) parseOpenAIEvent(evName string, data []byte) ([]streamEvent, error) {
	if strings.EqualFold(evName, "error") {
		t.hasError = true
		t.errMessage = ExtractErrorMessage(KindOpenAI, data)
		return []streamEvent{{Kind: streamEventError, ErrorMsg: t.errMessage}}, nil
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		t.sawTerminal = true
		return []streamEvent{{Kind: streamEventFinish, StopReason: t.effectiveStopReason()}}, nil
	}
	obj, err := decodeJSONObjectWithNumbers(data)
	if err != nil {
		return nil, nil
	}
	if obj["error"] != nil {
		t.hasError = true
		t.errMessage = ExtractErrorMessage(KindOpenAI, data)
		return []streamEvent{{Kind: streamEventError, ErrorMsg: t.errMessage}}, nil
	}
	if id := strings.TrimSpace(asString(obj["id"])); id != "" && t.respID == "" {
		t.respID = id
	}
	if m := strings.TrimSpace(asString(obj["model"])); m != "" && t.model == "" {
		t.model = m
	}

	var events []streamEvent
	if uObj, ok := obj["usage"].(map[string]any); ok {
		pt, _ := asInt(uObj["prompt_tokens"])
		ct, _ := asInt(uObj["completion_tokens"])
		tt, _ := asInt(uObj["total_tokens"])
		var cached int
		if det, okD := uObj["prompt_tokens_details"].(map[string]any); okD {
			cached, _ = asInt(det["cached_tokens"])
		}
		if pt > 0 || ct > 0 || tt > 0 {
			u := normalizeCanonicalUsage(CanonicalUsage{
				PromptTokens:     pt,
				CompletionTokens: ct,
				TotalTokens:      tt,
				CachedTokens:     cached,
			})
			t.usage = u
			t.sawUsage = true
			events = append(events, streamEvent{Kind: streamEventUsage, Usage: &u})
		}
	}

	if choices, ok := obj["choices"].([]any); ok && len(choices) > 0 {
		if c0, okC := choices[0].(map[string]any); okC {
			if delta, okD := c0["delta"].(map[string]any); okD {
				reasoning := asString(delta["reasoning_content"])
				if reasoning == "" {
					reasoning = asString(delta["reasoning"])
				}
				if reasoning != "" {
					t.sawContentData = true
					events = append(events, streamEvent{Kind: streamEventThinkingDelta, Thinking: reasoning})
				}
				if content := asString(delta["content"]); content != "" {
					t.sawContentData = true
					events = append(events, streamEvent{Kind: streamEventTextDelta, Text: content})
				}
				if tcs, okT := delta["tool_calls"].([]any); okT {
					for _, rawTC := range tcs {
						tcm, okTC := rawTC.(map[string]any)
						if !okTC {
							continue
						}
						idx, hasIdx := asInt(tcm["index"])
						if !hasIdx {
							idx = 0
						}
						id := strings.TrimSpace(asString(tcm["id"]))
						fn, _ := tcm["function"].(map[string]any)
						name := strings.TrimSpace(asString(fn["name"]))
						args := asString(fn["arguments"])

						st, exists := t.openAIToolsSeen[idx]
						if !exists {
							if len(t.openAIToolsSeen) >= maxStreamTrackedTools {
								return nil, t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
							}
							t.sawToolCall = true
							t.sawContentData = true
							if id == "" {
								id = fmt.Sprintf("call_%d", idx+1)
							}
							st = &streamToolState{id: id, name: name}
							t.openAIToolsSeen[idx] = st
							events = append(events, streamEvent{
								Kind:      streamEventToolCallStart,
								ToolIndex: idx,
								ToolID:    id,
								ToolName:  name,
							})
						} else {
							if id != "" && st.id == "" {
								st.id = id
							}
							if name != "" && st.name == "" {
								st.name = name
							}
						}
						if args != "" {
							t.sawContentData = true
							events = append(events, streamEvent{
								Kind:      streamEventToolCallDelta,
								ToolIndex: idx,
								ToolID:    st.id,
								ToolName:  st.name,
								ToolArgs:  args,
							})
						}
					}
				}
			}
			if fr := strings.TrimSpace(asString(c0["finish_reason"])); fr != "" {
				t.pendingStop = normalizeOpenAIStopReason(fr)
				t.sawTerminal = true
				// Defer final streamEventFinish until [DONE] or Flush() so any subsequent
				// stream_options.include_usage chunk is captured into message_delta/response.completed!
			}
		}
	}
	return events, nil
}

func (t *StreamTranslator) parseAnthropicEvent(evName string, data []byte) ([]streamEvent, error) {
	obj, err := decodeJSONObjectWithNumbers(data)
	if err != nil {
		if strings.EqualFold(evName, "error") {
			t.hasError = true
			t.errMessage = string(bytes.TrimSpace(data))
			return []streamEvent{{Kind: streamEventError, ErrorMsg: t.errMessage}}, nil
		}
		return nil, nil
	}
	evType := strings.ToLower(strings.TrimSpace(asString(obj["type"])))
	if evType == "" {
		evType = strings.ToLower(strings.TrimSpace(evName))
	}

	switch evType {
	case "error":
		t.hasError = true
		t.errMessage = ExtractErrorMessage(KindAnthropic, data)
		return []streamEvent{{Kind: streamEventError, ErrorMsg: t.errMessage}}, nil
	case "ping":
		return nil, nil
	case "message_start":
		if msg, ok := obj["message"].(map[string]any); ok {
			if id := strings.TrimSpace(asString(msg["id"])); id != "" && t.respID == "" {
				t.respID = id
			}
			if m := strings.TrimSpace(asString(msg["model"])); m != "" && t.model == "" {
				t.model = m
			}
			if uObj, okU := msg["usage"].(map[string]any); okU {
				inTok, _ := asInt(uObj["input_tokens"])
				cacheCreate, _ := asInt(uObj["cache_creation_input_tokens"])
				cacheRead, _ := asInt(uObj["cache_read_input_tokens"])
				outTok, _ := asInt(uObj["output_tokens"])
				totalIn := safeAddInt(safeAddInt(max(0, inTok), max(0, cacheCreate)), max(0, cacheRead))
				if totalIn > 0 {
					t.usage.PromptTokens = totalIn
					t.usage.CachedTokens = max(0, cacheRead)
					t.usage.CacheCreationTokens = max(0, cacheCreate)
				}
				if outTok > 0 {
					t.usage.CompletionTokens = outTok
				}
				t.usage = normalizeCanonicalUsage(t.usage)
				t.sawUsage = true
				u := t.usage
				return []streamEvent{{Kind: streamEventUsage, Usage: &u}}, nil
			}
		}
		return nil, nil
	case "content_block_start":
		idx, _ := asInt(obj["index"])
		cb, ok := obj["content_block"].(map[string]any)
		if !ok {
			return nil, nil
		}
		cbType := strings.ToLower(strings.TrimSpace(asString(cb["type"])))
		switch cbType {
		case "tool_use":
			if _, exists := t.anthBlockToTool[idx]; !exists && (len(t.anthBlockToTool) >= maxStreamTrackedTools || t.nextToolIdx >= maxStreamTrackedTools) {
				return nil, t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
			}
			toolIdx := t.nextToolIdx
			t.nextToolIdx++
			t.anthBlockToTool[idx] = toolIdx
			t.sawToolCall = true
			t.sawContentData = true
			id := strings.TrimSpace(asString(cb["id"]))
			if id == "" {
				id = fmt.Sprintf("call_%d", toolIdx+1)
			}
			name := strings.TrimSpace(asString(cb["name"]))
			return []streamEvent{{
				Kind:      streamEventToolCallStart,
				ToolIndex: toolIdx,
				ToolID:    id,
				ToolName:  name,
			}}, nil
		case "text":
			if txt := asString(cb["text"]); txt != "" {
				t.sawContentData = true
				return []streamEvent{{Kind: streamEventTextDelta, Text: txt}}, nil
			}
		case "thinking":
			if th := asString(cb["thinking"]); th != "" {
				t.sawContentData = true
				return []streamEvent{{Kind: streamEventThinkingDelta, Thinking: th}}, nil
			}
		}
		return nil, nil
	case "content_block_delta":
		idx, _ := asInt(obj["index"])
		delta, ok := obj["delta"].(map[string]any)
		if !ok {
			return nil, nil
		}
		switch strings.ToLower(strings.TrimSpace(asString(delta["type"]))) {
		case "text_delta":
			if txt := asString(delta["text"]); txt != "" {
				t.sawContentData = true
				return []streamEvent{{Kind: streamEventTextDelta, Text: txt}}, nil
			}
		case "thinking_delta":
			if th := asString(delta["thinking"]); th != "" {
				t.sawContentData = true
				return []streamEvent{{Kind: streamEventThinkingDelta, Thinking: th}}, nil
			}
		case "input_json_delta":
			if partial := asString(delta["partial_json"]); partial != "" {
				toolIdx, ok := t.anthBlockToTool[idx]
				if !ok {
					toolIdx = idx
				}
				t.sawContentData = true
				return []streamEvent{{
					Kind:      streamEventToolCallDelta,
					ToolIndex: toolIdx,
					ToolArgs:  partial,
				}}, nil
			}
		}
		return nil, nil
	case "message_delta":
		if delta, ok := obj["delta"].(map[string]any); ok {
			if sr := strings.TrimSpace(asString(delta["stop_reason"])); sr != "" {
				t.pendingStop = normalizeAnthropicStopReason(sr)
			}
		}
		if uObj, ok := obj["usage"].(map[string]any); ok {
			if outTok, okO := asInt(uObj["output_tokens"]); okO && outTok >= 0 {
				t.usage.CompletionTokens = outTok
			}
			inTok, _ := asInt(uObj["input_tokens"])
			cacheCreate, _ := asInt(uObj["cache_creation_input_tokens"])
			cacheRead, _ := asInt(uObj["cache_read_input_tokens"])
			totalIn := safeAddInt(safeAddInt(max(0, inTok), max(0, cacheCreate)), max(0, cacheRead))
			if totalIn > 0 && t.usage.PromptTokens == 0 {
				t.usage.PromptTokens = totalIn
				t.usage.CachedTokens = max(0, cacheRead)
				t.usage.CacheCreationTokens = max(0, cacheCreate)
			}
			t.usage.TotalTokens = safeAddInt(t.usage.PromptTokens, t.usage.CompletionTokens)
			t.sawUsage = true
			u := t.usage
			return []streamEvent{{Kind: streamEventUsage, Usage: &u}}, nil
		}
		return nil, nil
	case "message_stop":
		t.sawTerminal = true
		return []streamEvent{{Kind: streamEventFinish, StopReason: t.effectiveStopReason()}}, nil
	default:
		return nil, nil
	}
}

func (t *StreamTranslator) parseGeminiEvent(evName string, data []byte) ([]streamEvent, error) {
	if strings.EqualFold(evName, "error") {
		t.hasError = true
		t.errMessage = ExtractErrorMessage(KindGemini, data)
		return []streamEvent{{Kind: streamEventError, ErrorMsg: t.errMessage}}, nil
	}
	obj, err := decodeJSONObjectWithNumbers(data)
	if err != nil {
		return nil, nil
	}
	if obj["error"] != nil {
		t.hasError = true
		t.errMessage = ExtractErrorMessage(KindGemini, data)
		return []streamEvent{{Kind: streamEventError, ErrorMsg: t.errMessage}}, nil
	}
	if id := strings.TrimSpace(asString(obj["responseId"])); id != "" && t.respID == "" {
		t.respID = id
	}
	if m := strings.TrimSpace(asString(obj["modelVersion"])); m != "" && t.model == "" {
		t.model = m
	}

	var events []streamEvent
	hasUsageInChunk := false
	if meta := firstMap(obj, "usageMetadata", "usage_metadata"); meta != nil {
		pt, _ := asInt(firstAny(meta, "promptTokenCount", "prompt_token_count"))
		ct, _ := asInt(firstAny(meta, "candidatesTokenCount", "candidates_token_count"))
		thoughts, _ := asInt(firstAny(meta, "thoughtsTokenCount", "thoughts_token_count"))
		tt, _ := asInt(firstAny(meta, "totalTokenCount", "total_token_count"))
		cached, _ := asInt(firstAny(meta, "cachedContentTokenCount", "cached_content_token_count"))
		compTok := ct
		if thoughts > 0 && tt >= pt+ct+thoughts {
			compTok += thoughts
		} else if compTok == 0 && tt > pt {
			compTok = tt - pt
		}
		if pt > 0 || compTok > 0 || tt > 0 {
			u := normalizeCanonicalUsage(CanonicalUsage{
				PromptTokens:     max(0, pt),
				CompletionTokens: max(0, compTok),
				TotalTokens:      max(0, tt),
				CachedTokens:     max(0, cached),
			})
			t.usage = u
			t.sawUsage = true
			hasUsageInChunk = true
			events = append(events, streamEvent{Kind: streamEventUsage, Usage: &u})
		}
	}

	if cands, ok := obj["candidates"].([]any); ok && len(cands) > 0 {
		if c0, okC := cands[0].(map[string]any); okC {
			if content, okCt := c0["content"].(map[string]any); okCt {
				if parts, okP := content["parts"].([]any); okP {
					for _, rp := range parts {
						pm, okM := rp.(map[string]any)
						if !okM {
							continue
						}
						if fc := firstMap(pm, "functionCall", "function_call"); fc != nil {
							if t.nextToolIdx >= maxStreamTrackedTools {
								return nil, t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
							}
							toolIdx := t.nextToolIdx
							t.nextToolIdx++
							t.sawToolCall = true
							t.sawContentData = true
							id := strings.TrimSpace(asString(fc["id"]))
							if id == "" {
								id = fmt.Sprintf("call_%d", toolIdx+1)
							}
							name := strings.TrimSpace(asString(fc["name"]))
							args := marshalToolArguments(fc["args"])
							events = append(events, streamEvent{
								Kind:      streamEventToolCallComplete,
								ToolIndex: toolIdx,
								ToolID:    id,
								ToolName:  name,
								ToolArgs:  args,
							})
							continue
						}
						if asBool(pm["thought"]) {
							if txt := asString(pm["text"]); txt != "" {
								t.sawContentData = true
								events = append(events, streamEvent{Kind: streamEventThinkingDelta, Thinking: txt})
							}
							continue
						}
						if txt, okT := pm["text"].(string); okT && txt != "" {
							t.sawContentData = true
							events = append(events, streamEvent{Kind: streamEventTextDelta, Text: txt})
						}
					}
				}
			}
			if fr := strings.TrimSpace(asString(firstAny(c0, "finishReason", "finish_reason"))); fr != "" {
				t.pendingStop = normalizeGeminiStopReason(fr)
				t.sawTerminal = true
				t.geminiHasFinish = true
				if hasUsageInChunk {
					events = append(events, streamEvent{Kind: streamEventFinish, StopReason: t.effectiveStopReason()})
				}
			}
		}
	} else if pf := firstMap(obj, "promptFeedback", "prompt_feedback"); pf != nil {
		if br := strings.TrimSpace(asString(firstAny(pf, "blockReason", "block_reason"))); br != "" {
			t.pendingStop = "content_filter"
			t.sawTerminal = true
			t.geminiHasFinish = true
			if hasUsageInChunk {
				events = append(events, streamEvent{Kind: streamEventFinish, StopReason: t.effectiveStopReason()})
			}
		} else if t.geminiHasFinish && hasUsageInChunk && !t.finished {
			events = append(events, streamEvent{Kind: streamEventFinish, StopReason: t.effectiveStopReason()})
		}
	} else if t.geminiHasFinish && hasUsageInChunk && !t.finished {
		// Trailing usageMetadata-only chunk after finishReason.
		events = append(events, streamEvent{Kind: streamEventFinish, StopReason: t.effectiveStopReason()})
	}
	return events, nil
}

// ==================== Downstream Stream Emitters ====================

func (t *StreamTranslator) emitEvents(events []streamEvent) ([]byte, error) {
	var (
		buf bytes.Buffer
		err error
	)
	switch t.dstProto {
	case KindAnthropic:
		err = t.emitAnthropic(&buf, events)
	case KindOpenAI:
		err = t.emitOpenAI(&buf, events)
	case KindGemini:
		err = t.emitGemini(&buf, events)
	case KindResponses:
		err = t.emitResponses(&buf, events)
	}
	return buf.Bytes(), err
}

func writeNamedSSE(buf *bytes.Buffer, eventName string, payload any) {
	b, err := marshalJSONNoEscape(payload)
	if err != nil {
		return
	}
	if eventName != "" {
		buf.WriteString("event: ")
		buf.WriteString(eventName)
		buf.WriteByte('\n')
	}
	buf.WriteString("data: ")
	buf.Write(b)
	buf.WriteString("\n\n")
}

// --- 1. Anthropic Messages SSE Emitter ---

func (t *StreamTranslator) ensureAnthropicStart(buf *bytes.Buffer) {
	if t.started {
		return
	}
	t.started = true
	msgID := strings.TrimSpace(t.respID)
	if msgID == "" {
		msgID = fmt.Sprintf("msg_%d", t.created)
	} else if !strings.HasPrefix(msgID, "msg_") {
		msgID = "msg_" + sanitizeToolCallID(msgID)
	}
	startUsage := encodeAnthropicUsageMap(CanonicalUsage{
		PromptTokens:        t.usage.PromptTokens,
		CachedTokens:        t.usage.CachedTokens,
		CacheCreationTokens: t.usage.CacheCreationTokens,
	})
	startUsage["output_tokens"] = 0
	writeNamedSSE(buf, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            msgID,
			"type":          "message",
			"role":          "assistant",
			"content":       []any{},
			"model":         t.model,
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         startUsage,
		},
	})
}

func (t *StreamTranslator) closeAnthropicBlock(buf *bytes.Buffer) {
	if !t.anthBlockOpen {
		return
	}
	writeNamedSSE(buf, "content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": t.anthBlockIdx,
	})
	t.anthBlockOpen = false
	t.anthBlockType = ""
}

func (t *StreamTranslator) openAnthropicBlock(buf *bytes.Buffer, blockType string, contentBlock map[string]any) int {
	t.ensureAnthropicStart(buf)
	t.closeAnthropicBlock(buf)
	idx := t.anthNextBlock
	t.anthNextBlock++
	t.anthBlockIdx = idx
	t.anthBlockOpen = true
	t.anthBlockType = blockType
	writeNamedSSE(buf, "content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         idx,
		"content_block": contentBlock,
	})
	return idx
}

func (t *StreamTranslator) flushAnthropicTools(buf *bytes.Buffer) {
	if t.anthBlockOpen && t.anthBlockType == "tool_use" {
		if st := t.anthTools[t.anthActiveTool]; st != nil {
			st.closed = true
		}
		t.closeAnthropicBlock(buf)
	}
	for _, idx := range t.anthToolQueue {
		st := t.anthTools[idx]
		if st == nil || st.closed || st.started {
			continue
		}
		callID := sanitizeToolCallID(st.id)
		if st.id == "" {
			callID = fmt.Sprintf("call_%d", idx+1)
		}
		t.openAnthropicBlock(buf, "tool_use", map[string]any{
			"type":  "tool_use",
			"id":    callID,
			"name":  st.name,
			"input": map[string]any{},
		})
		t.anthActiveTool = idx
		st.started = true
		if args := st.args.String(); args != "" {
			writeNamedSSE(buf, "content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": t.anthBlockIdx,
				"delta": map[string]any{
					"type":         "input_json_delta",
					"partial_json": args,
				},
			})
		}
		st.args.Reset()
		st.closed = true
		t.closeAnthropicBlock(buf)
	}
	t.anthToolQueue = nil
}

func (t *StreamTranslator) emitAnthropic(buf *bytes.Buffer, events []streamEvent) error {
	for _, ev := range events {
		if t.finished && ev.Kind != streamEventError {
			continue
		}
		switch ev.Kind {
		case streamEventThinkingDelta:
			if t.anthBlockType == "tool_use" || len(t.anthToolQueue) > 0 {
				t.flushAnthropicTools(buf)
			}
			if !t.anthBlockOpen || t.anthBlockType != "thinking" {
				t.openAnthropicBlock(buf, "thinking", map[string]any{
					"type":     "thinking",
					"thinking": "",
				})
			}
			writeNamedSSE(buf, "content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": t.anthBlockIdx,
				"delta": map[string]any{
					"type":     "thinking_delta",
					"thinking": ev.Thinking,
				},
			})
		case streamEventTextDelta:
			if t.anthBlockType == "tool_use" || len(t.anthToolQueue) > 0 {
				t.flushAnthropicTools(buf)
			}
			if !t.anthBlockOpen || t.anthBlockType != "text" {
				t.openAnthropicBlock(buf, "text", map[string]any{
					"type": "text",
					"text": "",
				})
			}
			writeNamedSSE(buf, "content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": t.anthBlockIdx,
				"delta": map[string]any{
					"type": "text_delta",
					"text": ev.Text,
				},
			})
		case streamEventToolCallStart:
			callID := sanitizeToolCallID(ev.ToolID)
			if ev.ToolID == "" {
				callID = fmt.Sprintf("call_%d", ev.ToolIndex+1)
			}
			st, exists := t.anthTools[ev.ToolIndex]
			if exists {
				if st.id == "" {
					st.id = callID
				}
				if st.name == "" && ev.ToolName != "" {
					st.name = ev.ToolName
				}
				continue
			}
			if len(t.anthTools) >= maxStreamTrackedTools {
				return t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
			}
			st = &streamToolState{id: callID, name: ev.ToolName}
			t.anthTools[ev.ToolIndex] = st
			if !t.anthBlockOpen || t.anthBlockType != "tool_use" {
				t.openAnthropicBlock(buf, "tool_use", map[string]any{
					"type":  "tool_use",
					"id":    callID,
					"name":  ev.ToolName,
					"input": map[string]any{},
				})
				t.anthActiveTool = ev.ToolIndex
				st.started = true
			} else {
				t.anthToolQueue = append(t.anthToolQueue, ev.ToolIndex)
			}
		case streamEventToolCallDelta:
			st, exists := t.anthTools[ev.ToolIndex]
			if !exists {
				if len(t.anthTools) >= maxStreamTrackedTools {
					return t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
				}
				callID := sanitizeToolCallID(ev.ToolID)
				if ev.ToolID == "" {
					callID = fmt.Sprintf("call_%d", ev.ToolIndex+1)
				}
				st = &streamToolState{id: callID, name: ev.ToolName}
				t.anthTools[ev.ToolIndex] = st
				if !t.anthBlockOpen || t.anthBlockType != "tool_use" {
					t.openAnthropicBlock(buf, "tool_use", map[string]any{
						"type":  "tool_use",
						"id":    callID,
						"name":  ev.ToolName,
						"input": map[string]any{},
					})
					t.anthActiveTool = ev.ToolIndex
					st.started = true
				} else {
					t.anthToolQueue = append(t.anthToolQueue, ev.ToolIndex)
				}
			} else {
				if st.id == "" && ev.ToolID != "" {
					st.id = sanitizeToolCallID(ev.ToolID)
				}
				if st.name == "" && ev.ToolName != "" {
					st.name = ev.ToolName
				}
			}
			if ev.ToolArgs != "" && !st.closed {
				if t.anthBlockOpen && t.anthBlockType == "tool_use" && t.anthActiveTool == ev.ToolIndex {
					writeNamedSSE(buf, "content_block_delta", map[string]any{
						"type":  "content_block_delta",
						"index": t.anthBlockIdx,
						"delta": map[string]any{
							"type":         "input_json_delta",
							"partial_json": ev.ToolArgs,
						},
					})
				} else {
					if err := t.reserveBufferBytes(len(ev.ToolArgs)); err != nil {
						return err
					}
					st.args.WriteString(ev.ToolArgs)
				}
			}
		case streamEventToolCallComplete:
			callID := sanitizeToolCallID(ev.ToolID)
			if ev.ToolID == "" {
				callID = fmt.Sprintf("call_%d", ev.ToolIndex+1)
			}
			if _, exists := t.anthTools[ev.ToolIndex]; !exists && len(t.anthTools) >= maxStreamTrackedTools {
				return t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
			}
			if t.anthBlockOpen && t.anthBlockType == "tool_use" {
				st := &streamToolState{id: callID, name: ev.ToolName}
				if ev.ToolArgs != "" {
					if err := t.reserveBufferBytes(len(ev.ToolArgs)); err != nil {
						return err
					}
					st.args.WriteString(ev.ToolArgs)
				}
				t.anthTools[ev.ToolIndex] = st
				t.anthToolQueue = append(t.anthToolQueue, ev.ToolIndex)
				continue
			}
			t.anthTools[ev.ToolIndex] = &streamToolState{id: callID, name: ev.ToolName, started: true, closed: true}
			t.openAnthropicBlock(buf, "tool_use", map[string]any{
				"type":  "tool_use",
				"id":    callID,
				"name":  ev.ToolName,
				"input": map[string]any{},
			})
			t.anthActiveTool = ev.ToolIndex
			if ev.ToolArgs != "" {
				writeNamedSSE(buf, "content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": t.anthBlockIdx,
					"delta": map[string]any{
						"type":         "input_json_delta",
						"partial_json": ev.ToolArgs,
					},
				})
			}
			t.closeAnthropicBlock(buf)
		case streamEventFinish:
			t.ensureAnthropicStart(buf)
			t.flushAnthropicTools(buf)
			t.closeAnthropicBlock(buf)
			writeNamedSSE(buf, "message_delta", map[string]any{
				"type": "message_delta",
				"delta": map[string]any{
					"stop_reason":   toAnthropicStopReason(ev.StopReason),
					"stop_sequence": nil,
				},
				"usage": encodeAnthropicUsageMap(t.usage),
			})
			writeNamedSSE(buf, "message_stop", map[string]any{
				"type": "message_stop",
			})
			t.finished = true
		case streamEventError:
			msg := ev.ErrorMsg
			if msg == "" {
				msg = "upstream stream error"
			}
			writeNamedSSE(buf, "error", map[string]any{
				"type": "error",
				"error": map[string]any{
					"type":    "api_error",
					"message": msg,
				},
			})
			t.finished = true
		}
	}
	return nil
}

// --- 2. OpenAI Chat SSE Emitter ---

func (t *StreamTranslator) openAIChunkBase() map[string]any {
	id := strings.TrimSpace(t.respID)
	if id == "" {
		id = fmt.Sprintf("chatcmpl-%d", t.created)
	}
	return map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": t.created,
		"model":   t.model,
	}
}

func (t *StreamTranslator) trackOpenAIToolIndex(idx int, hasArgs bool) error {
	prev, exists := t.openAIToolHasArgs[idx]
	if !exists {
		if len(t.openAIToolHasArgs) >= maxStreamTrackedTools {
			return t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
		}
		t.openAIToolHasArgs[idx] = hasArgs
		t.openAIToolOrder = append(t.openAIToolOrder, idx)
		return nil
	}
	if hasArgs && !prev {
		t.openAIToolHasArgs[idx] = true
	}
	return nil
}

func (t *StreamTranslator) emitOpenAI(buf *bytes.Buffer, events []streamEvent) error {
	for _, ev := range events {
		if t.finished && ev.Kind != streamEventError {
			continue
		}
		switch ev.Kind {
		case streamEventThinkingDelta:
			t.started = true
			delta := map[string]any{"reasoning_content": ev.Thinking}
			if !t.openAISentRole {
				delta["role"] = "assistant"
				t.openAISentRole = true
			}
			chunk := t.openAIChunkBase()
			chunk["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}
			writeNamedSSE(buf, "", chunk)
		case streamEventTextDelta:
			t.started = true
			delta := map[string]any{"content": ev.Text}
			if !t.openAISentRole {
				delta["role"] = "assistant"
				t.openAISentRole = true
			}
			chunk := t.openAIChunkBase()
			chunk["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}
			writeNamedSSE(buf, "", chunk)
		case streamEventToolCallStart:
			if err := t.trackOpenAIToolIndex(ev.ToolIndex, false); err != nil {
				return err
			}
			t.started = true
			delta := map[string]any{
				"tool_calls": []any{
					map[string]any{
						"index": ev.ToolIndex,
						"id":    ev.ToolID,
						"type":  "function",
						"function": map[string]any{
							"name":      ev.ToolName,
							"arguments": "",
						},
					},
				},
			}
			if !t.openAISentRole {
				delta["role"] = "assistant"
				t.openAISentRole = true
			}
			chunk := t.openAIChunkBase()
			chunk["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}
			writeNamedSSE(buf, "", chunk)
		case streamEventToolCallDelta:
			if err := t.trackOpenAIToolIndex(ev.ToolIndex, strings.TrimSpace(ev.ToolArgs) != ""); err != nil {
				return err
			}
			t.started = true
			delta := map[string]any{
				"tool_calls": []any{
					map[string]any{
						"index": ev.ToolIndex,
						"function": map[string]any{
							"arguments": ev.ToolArgs,
						},
					},
				},
			}
			chunk := t.openAIChunkBase()
			chunk["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}
			writeNamedSSE(buf, "", chunk)
		case streamEventToolCallComplete:
			if err := t.trackOpenAIToolIndex(ev.ToolIndex, true); err != nil {
				return err
			}
			t.started = true
			delta := map[string]any{
				"tool_calls": []any{
					map[string]any{
						"index": ev.ToolIndex,
						"id":    ev.ToolID,
						"type":  "function",
						"function": map[string]any{
							"name":      ev.ToolName,
							"arguments": ensureJSONObjectString(ev.ToolArgs),
						},
					},
				},
			}
			if !t.openAISentRole {
				delta["role"] = "assistant"
				t.openAISentRole = true
			}
			chunk := t.openAIChunkBase()
			chunk["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}
			writeNamedSSE(buf, "", chunk)
		case streamEventFinish:
			t.started = true
			for _, idx := range t.openAIToolOrder {
				if !t.openAIToolHasArgs[idx] {
					t.openAIToolHasArgs[idx] = true
					argDelta := map[string]any{
						"tool_calls": []any{
							map[string]any{
								"index": idx,
								"function": map[string]any{
									"arguments": "{}",
								},
							},
						},
					}
					argChunk := t.openAIChunkBase()
					argChunk["choices"] = []any{map[string]any{"index": 0, "delta": argDelta, "finish_reason": nil}}
					writeNamedSSE(buf, "", argChunk)
				}
			}
			finChunk := t.openAIChunkBase()
			finChunk["choices"] = []any{
				map[string]any{
					"index":         0,
					"delta":         map[string]any{},
					"finish_reason": toOpenAIStopReason(ev.StopReason),
				},
			}
			writeNamedSSE(buf, "", finChunk)
			if t.sawUsage || t.usage.PromptTokens > 0 || t.usage.CompletionTokens > 0 {
				usageChunk := t.openAIChunkBase()
				usageChunk["choices"] = []any{}
				usageChunk["usage"] = encodeOpenAIUsageMap(t.usage)
				writeNamedSSE(buf, "", usageChunk)
			}
			buf.WriteString("data: [DONE]\n\n")
			t.finished = true
		case streamEventError:
			msg := ev.ErrorMsg
			if msg == "" {
				msg = "upstream stream error"
			}
			writeNamedSSE(buf, "", map[string]any{
				"error": map[string]any{
					"message": msg,
					"type":    "api_error",
				},
			})
			t.finished = true
		}
	}
	return nil
}

// --- 3. Gemini SSE Emitter ---

func (t *StreamTranslator) flushGeminiPendingTools(buf *bytes.Buffer) {
	if len(t.geminiToolOrder) == 0 {
		return
	}
	parts := make([]any, 0, len(t.geminiToolOrder))
	for _, idx := range t.geminiToolOrder {
		st := t.geminiTools[idx]
		if st == nil || st.closed {
			continue
		}
		st.closed = true
		fc := map[string]any{
			"name": st.name,
			"args": parseJSONObjectOrEmpty(st.args.String()),
		}
		if st.id != "" {
			fc["id"] = st.id
		}
		parts = append(parts, map[string]any{"functionCall": fc})
	}
	t.geminiToolOrder = nil
	if len(parts) > 0 {
		t.started = true
		writeNamedSSE(buf, "", map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": parts,
					},
				},
			},
		})
	}
}

func (t *StreamTranslator) emitGemini(buf *bytes.Buffer, events []streamEvent) error {
	for _, ev := range events {
		if t.finished && ev.Kind != streamEventError {
			continue
		}
		switch ev.Kind {
		case streamEventThinkingDelta:
			t.started = true
			writeNamedSSE(buf, "", map[string]any{
				"candidates": []any{
					map[string]any{
						"index": 0,
						"content": map[string]any{
							"role":  "model",
							"parts": []any{map[string]any{"thought": true, "text": ev.Thinking}},
						},
					},
				},
			})
		case streamEventTextDelta:
			t.started = true
			writeNamedSSE(buf, "", map[string]any{
				"candidates": []any{
					map[string]any{
						"index": 0,
						"content": map[string]any{
							"role":  "model",
							"parts": []any{map[string]any{"text": ev.Text}},
						},
					},
				},
			})
		case streamEventToolCallStart:
			st, exists := t.geminiTools[ev.ToolIndex]
			if !exists {
				if len(t.geminiTools) >= maxStreamTrackedTools {
					return t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
				}
				st = &streamToolState{id: ev.ToolID, name: ev.ToolName}
				t.geminiTools[ev.ToolIndex] = st
				t.geminiToolOrder = append(t.geminiToolOrder, ev.ToolIndex)
			} else {
				if ev.ToolID != "" {
					st.id = ev.ToolID
				}
				if ev.ToolName != "" {
					st.name = ev.ToolName
				}
			}
		case streamEventToolCallDelta:
			st, exists := t.geminiTools[ev.ToolIndex]
			if !exists {
				if len(t.geminiTools) >= maxStreamTrackedTools {
					return t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
				}
				st = &streamToolState{id: ev.ToolID, name: ev.ToolName}
				t.geminiTools[ev.ToolIndex] = st
				t.geminiToolOrder = append(t.geminiToolOrder, ev.ToolIndex)
			}
			if ev.ToolArgs != "" {
				if err := t.reserveBufferBytes(len(ev.ToolArgs)); err != nil {
					return err
				}
				st.args.WriteString(ev.ToolArgs)
			}
		case streamEventToolCallComplete:
			t.started = true
			fc := map[string]any{
				"name": ev.ToolName,
				"args": parseJSONObjectOrEmpty(ev.ToolArgs),
			}
			if ev.ToolID != "" {
				fc["id"] = ev.ToolID
			}
			writeNamedSSE(buf, "", map[string]any{
				"candidates": []any{
					map[string]any{
						"index": 0,
						"content": map[string]any{
							"role":  "model",
							"parts": []any{map[string]any{"functionCall": fc}},
						},
					},
				},
			})
		case streamEventFinish:
			t.flushGeminiPendingTools(buf)
			t.started = true
			out := map[string]any{
				"candidates": []any{
					map[string]any{
						"index":        0,
						"finishReason": toGeminiStopReason(ev.StopReason),
						"content": map[string]any{
							"role":  "model",
							"parts": []any{},
						},
					},
				},
				"usageMetadata": encodeGeminiUsageMap(t.usage),
			}
			if t.model != "" {
				out["modelVersion"] = t.model
			}
			writeNamedSSE(buf, "", out)
			t.finished = true
		case streamEventError:
			msg := ev.ErrorMsg
			if msg == "" {
				msg = "upstream stream error"
			}
			writeNamedSSE(buf, "", map[string]any{
				"error": map[string]any{
					"code":    502,
					"message": msg,
					"status":  "INTERNAL",
				},
			})
			t.finished = true
		}
	}
	return nil
}

// --- 4. OpenAI Responses SSE Emitter ---

func (t *StreamTranslator) responsesID() string {
	id := strings.TrimSpace(t.respID)
	if id == "" {
		return fmt.Sprintf("resp_%d", t.created)
	}
	if strings.HasPrefix(id, "resp_") {
		return id
	}
	return "resp_" + sanitizeToolCallID(id)
}

func (t *StreamTranslator) ensureResponsesCreated(buf *bytes.Buffer) {
	if t.started {
		return
	}
	t.started = true
	writeNamedSSE(buf, "response.created", map[string]any{
		"type": "response.created",
		"response": map[string]any{
			"id":         t.responsesID(),
			"object":     "response",
			"created_at": t.created,
			"status":     "in_progress",
			"model":      t.model,
			"output":     []any{},
		},
	})
}

func (t *StreamTranslator) setResponsesOutputItem(idx int, item any) {
	if idx < 0 {
		return
	}
	for len(t.respOutputItems) <= idx {
		t.respOutputItems = append(t.respOutputItems, nil)
	}
	t.respOutputItems[idx] = item
}

func (t *StreamTranslator) closeResponsesActiveItem(buf *bytes.Buffer) {
	switch t.respActiveKind {
	case "reasoning":
		txt := t.respActiveThink.String()
		t.respActiveThink.Reset()
		item := map[string]any{
			"id":   t.respActiveItem,
			"type": "reasoning",
			"summary": []any{
				map[string]any{"type": "summary_text", "text": txt},
			},
		}
		t.setResponsesOutputItem(t.respActiveIdx, item)
		writeNamedSSE(buf, "response.output_item.done", map[string]any{
			"type":         "response.output_item.done",
			"output_index": t.respActiveIdx,
			"item":         item,
		})
	case "message":
		txt := t.respActiveText.String()
		t.respActiveText.Reset()
		writeNamedSSE(buf, "response.output_text.done", map[string]any{
			"type":          "response.output_text.done",
			"item_id":       t.respActiveItem,
			"output_index":  t.respActiveIdx,
			"content_index": 0,
			"text":          txt,
		})
		item := map[string]any{
			"id":     t.respActiveItem,
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []any{
				map[string]any{
					"type":        "output_text",
					"text":        txt,
					"annotations": []any{},
				},
			},
		}
		t.setResponsesOutputItem(t.respActiveIdx, item)
		writeNamedSSE(buf, "response.output_item.done", map[string]any{
			"type":         "response.output_item.done",
			"output_index": t.respActiveIdx,
			"item":         item,
		})
	}
	t.respActiveKind = ""
	t.respActiveItem = ""
}

func (t *StreamTranslator) closeResponsesToolItem(buf *bytes.Buffer, st *streamToolState) {
	if st == nil || st.closed {
		return
	}
	st.closed = true
	args := ensureJSONObjectString(st.args.String())
	writeNamedSSE(buf, "response.function_call_arguments.done", map[string]any{
		"type":         "response.function_call_arguments.done",
		"item_id":      st.itemID,
		"output_index": st.outputIndex,
		"call_id":      st.id,
		"arguments":    args,
	})
	item := map[string]any{
		"id":        st.itemID,
		"type":      "function_call",
		"status":    "completed",
		"call_id":   st.id,
		"name":      st.name,
		"arguments": args,
	}
	t.setResponsesOutputItem(st.outputIndex, item)
	writeNamedSSE(buf, "response.output_item.done", map[string]any{
		"type":         "response.output_item.done",
		"output_index": st.outputIndex,
		"item":         item,
	})
}

func (t *StreamTranslator) closeResponsesOpenTools(buf *bytes.Buffer) {
	for _, toolIdx := range t.respToolOrder {
		t.closeResponsesToolItem(buf, t.respTools[toolIdx])
	}
}

func (t *StreamTranslator) emitResponses(buf *bytes.Buffer, events []streamEvent) error {
	for _, ev := range events {
		if t.finished && ev.Kind != streamEventError {
			continue
		}
		switch ev.Kind {
		case streamEventThinkingDelta:
			t.ensureResponsesCreated(buf)
			if t.respActiveKind != "reasoning" {
				t.closeResponsesActiveItem(buf)
				idx := t.respNextOutIdx
				t.respNextOutIdx++
				t.respActiveKind = "reasoning"
				t.respActiveIdx = idx
				t.respActiveItem = fmt.Sprintf("rs_%d", idx+1)
				writeNamedSSE(buf, "response.output_item.added", map[string]any{
					"type":         "response.output_item.added",
					"output_index": idx,
					"item": map[string]any{
						"id":      t.respActiveItem,
						"type":    "reasoning",
						"summary": []any{},
					},
				})
			}
			if err := t.reserveBufferBytes(len(ev.Thinking)); err != nil {
				return err
			}
			t.respActiveThink.WriteString(ev.Thinking)
			writeNamedSSE(buf, "response.reasoning_summary_text.delta", map[string]any{
				"type":          "response.reasoning_summary_text.delta",
				"item_id":       t.respActiveItem,
				"output_index":  t.respActiveIdx,
				"summary_index": 0,
				"delta":         ev.Thinking,
			})
		case streamEventTextDelta:
			t.ensureResponsesCreated(buf)
			if t.respActiveKind != "message" {
				t.closeResponsesActiveItem(buf)
				idx := t.respNextOutIdx
				t.respNextOutIdx++
				t.respActiveKind = "message"
				t.respActiveIdx = idx
				t.respActiveItem = fmt.Sprintf("msg_%d", idx+1)
				writeNamedSSE(buf, "response.output_item.added", map[string]any{
					"type":         "response.output_item.added",
					"output_index": idx,
					"item": map[string]any{
						"id":      t.respActiveItem,
						"type":    "message",
						"status":  "in_progress",
						"role":    "assistant",
						"content": []any{},
					},
				})
			}
			if err := t.reserveBufferBytes(len(ev.Text)); err != nil {
				return err
			}
			t.respActiveText.WriteString(ev.Text)
			writeNamedSSE(buf, "response.output_text.delta", map[string]any{
				"type":          "response.output_text.delta",
				"item_id":       t.respActiveItem,
				"output_index":  t.respActiveIdx,
				"content_index": 0,
				"delta":         ev.Text,
			})
		case streamEventToolCallStart:
			t.ensureResponsesCreated(buf)
			t.closeResponsesActiveItem(buf)
			if st, exists := t.respTools[ev.ToolIndex]; exists {
				if st.id == "" && ev.ToolID != "" {
					st.id = ev.ToolID
				}
				if st.name == "" && ev.ToolName != "" {
					st.name = ev.ToolName
				}
				continue
			}
			if len(t.respTools) >= maxStreamTrackedTools {
				return t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
			}
			idx := t.respNextOutIdx
			t.respNextOutIdx++
			callID := ev.ToolID
			if callID == "" {
				callID = fmt.Sprintf("call_%d", ev.ToolIndex+1)
			}
			itemID := fmt.Sprintf("fc_%d", idx+1)
			st := &streamToolState{
				id:          callID,
				name:        ev.ToolName,
				itemID:      itemID,
				outputIndex: idx,
				started:     true,
			}
			t.respTools[ev.ToolIndex] = st
			t.respToolOrder = append(t.respToolOrder, ev.ToolIndex)
			writeNamedSSE(buf, "response.output_item.added", map[string]any{
				"type":         "response.output_item.added",
				"output_index": idx,
				"item": map[string]any{
					"id":        itemID,
					"type":      "function_call",
					"status":    "in_progress",
					"call_id":   callID,
					"name":      ev.ToolName,
					"arguments": "",
				},
			})
		case streamEventToolCallDelta:
			t.ensureResponsesCreated(buf)
			st, exists := t.respTools[ev.ToolIndex]
			if !exists {
				if len(t.respTools) >= maxStreamTrackedTools {
					return t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
				}
				t.closeResponsesActiveItem(buf)
				idx := t.respNextOutIdx
				t.respNextOutIdx++
				callID := ev.ToolID
				if callID == "" {
					callID = fmt.Sprintf("call_%d", ev.ToolIndex+1)
				}
				itemID := fmt.Sprintf("fc_%d", idx+1)
				st = &streamToolState{
					id:          callID,
					name:        ev.ToolName,
					itemID:      itemID,
					outputIndex: idx,
					started:     true,
				}
				t.respTools[ev.ToolIndex] = st
				t.respToolOrder = append(t.respToolOrder, ev.ToolIndex)
				writeNamedSSE(buf, "response.output_item.added", map[string]any{
					"type":         "response.output_item.added",
					"output_index": idx,
					"item": map[string]any{
						"id":        itemID,
						"type":      "function_call",
						"status":    "in_progress",
						"call_id":   callID,
						"name":      ev.ToolName,
						"arguments": "",
					},
				})
			}
			if ev.ToolArgs != "" && !st.closed {
				if err := t.reserveBufferBytes(len(ev.ToolArgs)); err != nil {
					return err
				}
				st.args.WriteString(ev.ToolArgs)
				writeNamedSSE(buf, "response.function_call_arguments.delta", map[string]any{
					"type":         "response.function_call_arguments.delta",
					"item_id":      st.itemID,
					"output_index": st.outputIndex,
					"call_id":      st.id,
					"delta":        ev.ToolArgs,
				})
			}
		case streamEventToolCallComplete:
			t.ensureResponsesCreated(buf)
			t.closeResponsesActiveItem(buf)
			if _, exists := t.respTools[ev.ToolIndex]; !exists && len(t.respTools) >= maxStreamTrackedTools {
				return t.failLimit(fmt.Sprintf("stream tracked tool count exceeded %d limit", maxStreamTrackedTools))
			}
			idx := t.respNextOutIdx
			t.respNextOutIdx++
			callID := ev.ToolID
			if callID == "" {
				callID = fmt.Sprintf("call_%d", ev.ToolIndex+1)
			}
			itemID := fmt.Sprintf("fc_%d", idx+1)
			args := ensureJSONObjectString(ev.ToolArgs)
			if err := t.reserveBufferBytes(len(args)); err != nil {
				return err
			}
			st := &streamToolState{
				id:          callID,
				name:        ev.ToolName,
				itemID:      itemID,
				outputIndex: idx,
				started:     true,
			}
			st.args.WriteString(args)
			t.respTools[ev.ToolIndex] = st
			t.respToolOrder = append(t.respToolOrder, ev.ToolIndex)
			writeNamedSSE(buf, "response.output_item.added", map[string]any{
				"type":         "response.output_item.added",
				"output_index": idx,
				"item": map[string]any{
					"id":        itemID,
					"type":      "function_call",
					"status":    "in_progress",
					"call_id":   callID,
					"name":      ev.ToolName,
					"arguments": "",
				},
			})
			writeNamedSSE(buf, "response.function_call_arguments.delta", map[string]any{
				"type":         "response.function_call_arguments.delta",
				"item_id":      itemID,
				"output_index": idx,
				"call_id":      callID,
				"delta":        args,
			})
			t.closeResponsesToolItem(buf, st)
		case streamEventFinish:
			t.ensureResponsesCreated(buf)
			t.closeResponsesActiveItem(buf)
			t.closeResponsesOpenTools(buf)
			output := make([]any, 0, len(t.respOutputItems))
			for _, item := range t.respOutputItems {
				if item != nil {
					output = append(output, item)
				}
			}
			writeNamedSSE(buf, "response.completed", map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id":         t.responsesID(),
					"object":     "response",
					"created_at": t.created,
					"status":     "completed",
					"model":      t.model,
					"output":     output,
					"usage":      encodeResponsesUsageMap(t.usage),
				},
			})
			t.finished = true
		case streamEventError:
			t.ensureResponsesCreated(buf)
			msg := ev.ErrorMsg
			if msg == "" {
				msg = "upstream stream error"
			}
			writeNamedSSE(buf, "response.failed", map[string]any{
				"type": "response.failed",
				"response": map[string]any{
					"id":     t.responsesID(),
					"object": "response",
					"status": "failed",
					"model":  t.model,
					"error": map[string]any{
						"message": msg,
					},
				},
			})
			t.finished = true
		}
	}
	return nil
}
