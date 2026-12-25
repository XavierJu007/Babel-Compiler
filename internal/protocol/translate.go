package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// UnsupportedFeatureError is returned when cross-protocol translation encounters
// a provider-exclusive feature that cannot be faithfully represented in the
// target protocol. Babel NEVER silently drops such data.
type UnsupportedFeatureError struct {
	SourceProtocol Kind
	TargetProtocol Kind
	Feature        string
	Detail         string
}

func (e *UnsupportedFeatureError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Detail) != "" {
		return fmt.Sprintf("cross-protocol translation (%s -> %s) does not support provider-exclusive feature %q: %s",
			e.SourceProtocol, e.TargetProtocol, e.Feature, e.Detail)
	}
	return fmt.Sprintf("cross-protocol translation (%s -> %s) does not support provider-exclusive feature %q",
		e.SourceProtocol, e.TargetProtocol, e.Feature)
}

// IsSupportedTargetProtocol reports whether k is a valid outbound cross-protocol
// translation target ("openai", "anthropic", or "gemini").
func IsSupportedTargetProtocol(k Kind) bool {
	switch NormalizeKind(string(k)) {
	case KindOpenAI, KindAnthropic, KindGemini:
		return true
	default:
		return false
	}
}

// CanonicalPartKind identifies the normalized kind of a content part.
type CanonicalPartKind string

const (
	PartText       CanonicalPartKind = "text"
	PartThinking   CanonicalPartKind = "thinking"
	PartImage      CanonicalPartKind = "image"
	PartToolCall   CanonicalPartKind = "tool_call"
	PartToolResult CanonicalPartKind = "tool_result"
)

// CanonicalImage represents an image attachment in either URL or base64 form.
type CanonicalImage struct {
	URL       string
	MediaType string
	Base64    string
}

// CanonicalToolCall represents a single model-invoked tool/function call.
type CanonicalToolCall struct {
	ID        string
	Name      string
	Arguments string // JSON object string, e.g. "{}"
}

// CanonicalToolResult represents the output returned for a prior tool call.
type CanonicalToolResult struct {
	CallID  string
	Name    string
	Content string
	IsError bool
}

// CanonicalPart is a single typed segment within a CanonicalMessage or CanonicalResponse.
type CanonicalPart struct {
	Kind       CanonicalPartKind
	Text       string
	Thinking   string
	Signature  string
	Image      *CanonicalImage
	ToolCall   *CanonicalToolCall
	ToolResult *CanonicalToolResult
}

// CanonicalMessage represents one normalized turn in a conversation.
// Role is one of "user", "assistant", or "tool".
type CanonicalMessage struct {
	Role  string
	Parts []CanonicalPart
}

// CanonicalTool represents a normalized function/tool declaration.
type CanonicalTool struct {
	Name        string
	Description string
	Parameters  map[string]any
	Strict      *bool
}

// CanonicalToolChoice represents normalized tool-selection constraints.
type CanonicalToolChoice struct {
	Mode string // "" | "auto" | "none" | "required" | "tool"
	Name string // set when Mode == "tool"
}

// CanonicalRequest is the provider-agnostic internal representation of an LLM request.
type CanonicalRequest struct {
	SourceProtocol Kind
	Model          string
	System         []string
	Messages       []CanonicalMessage
	Tools          []CanonicalTool
	ToolChoice     *CanonicalToolChoice
	Temperature    *float64
	TopP           *float64
	MaxTokens      *int
	Stop           []string
	Stream         bool
	ThinkingBudget *int
}

// CanonicalUsage captures full normalized token accounting across all protocols.
type CanonicalUsage struct {
	PromptTokens        int
	CompletionTokens    int
	TotalTokens         int
	CachedTokens        int
	CacheCreationTokens int
}

// ToProtocolUsage converts CanonicalUsage into Babel's standard protocol.Usage summary.
func (u CanonicalUsage) ToProtocolUsage() Usage {
	return Usage{
		PromptTokens:        u.PromptTokens,
		CachedTokens:        u.CachedTokens,
		CacheCreationTokens: u.CacheCreationTokens,
	}
}

// CanonicalResponse is the provider-agnostic internal representation of a non-streaming response.
type CanonicalResponse struct {
	ID         string
	Model      string
	Parts      []CanonicalPart
	StopReason string // canonical: "end_turn" | "max_tokens" | "tool_use" | "stop_sequence" | "content_filter"
	Usage      CanonicalUsage
}

// TranslateRequestOptions supplies request-context metadata needed when decoding
// or rewriting cross-protocol requests (such as Gemini path-encoded models or route rewrites).
type TranslateRequestOptions struct {
	ModelOverride string
	RequestPath   string
	StreamHint    bool
}

// TranslateRequest decodes rawBody from srcProto into CanonicalRequest (enforcing
// strict fidelity boundaries against dstProto) and encodes it to dstProto.
func TranslateRequest(srcProto, dstProto Kind, rawBody []byte, opts TranslateRequestOptions) ([]byte, *CanonicalRequest, error) {
	src := NormalizeKind(string(srcProto))
	dst := NormalizeKind(string(dstProto))
	if !IsSupportedTargetProtocol(dst) {
		return nil, nil, fmt.Errorf("unsupported target protocol %q (must be openai, anthropic, or gemini)", dstProto)
	}
	req, err := DecodeRequest(src, dst, rawBody, opts)
	if err != nil {
		return nil, nil, err
	}
	encoded, err := EncodeRequest(dst, req)
	if err != nil {
		return nil, nil, err
	}
	return encoded, req, nil
}

// DecodeRequest parses rawBody from srcProto into the CanonicalRequest IR.
// When dstProto differs from srcProto, any provider-exclusive feature that cannot
// be faithfully represented in dstProto returns a typed *UnsupportedFeatureError.
func DecodeRequest(srcProto, dstProto Kind, rawBody []byte, opts TranslateRequestOptions) (*CanonicalRequest, error) {
	src := NormalizeKind(string(srcProto))
	dst := NormalizeKind(string(dstProto))
	payload, err := decodeJSONObjectWithNumbers(rawBody)
	if err != nil {
		return nil, fmt.Errorf("invalid %s JSON request: %w", src, err)
	}
	strictCross := dst != "" && dst != src

	var req *CanonicalRequest
	switch src {
	case KindAnthropic:
		req, err = decodeAnthropicRequest(payload, dst, strictCross)
	case KindOpenAI:
		req, err = decodeOpenAIRequest(payload, dst, strictCross)
	case KindGemini:
		req, err = decodeGeminiRequest(payload, dst, strictCross, opts)
	case KindResponses:
		req, err = decodeResponsesRequest(payload, dst, strictCross)
	default:
		return nil, fmt.Errorf("unsupported source protocol %q", srcProto)
	}
	if err != nil {
		return nil, err
	}
	req.SourceProtocol = src
	if override := strings.TrimSpace(opts.ModelOverride); override != "" {
		req.Model = override
	}
	if opts.StreamHint {
		req.Stream = true
	}
	return req, nil
}

// EncodeRequest encodes a CanonicalRequest into dstProto wire JSON without HTML escaping.
func EncodeRequest(dstProto Kind, req *CanonicalRequest) ([]byte, error) {
	if req == nil {
		return nil, fmt.Errorf("canonical request is nil")
	}
	dst := NormalizeKind(string(dstProto))
	var out map[string]any
	switch dst {
	case KindOpenAI:
		out = encodeOpenAIRequest(req)
	case KindAnthropic:
		out = encodeAnthropicRequest(req)
	case KindGemini:
		out = encodeGeminiRequest(req)
	default:
		return nil, fmt.Errorf("unsupported target protocol %q", dstProto)
	}
	return marshalJSONNoEscape(out)
}

// TranslateResponse decodes a non-streaming upstream response from srcProto and
// encodes it to dstProto (supporting openai, anthropic, gemini, and responses).
func TranslateResponse(srcProto, dstProto Kind, rawBody []byte, modelHint string) ([]byte, *CanonicalResponse, error) {
	src := NormalizeKind(string(srcProto))
	dst := NormalizeKind(string(dstProto))
	resp, err := DecodeResponse(src, rawBody, modelHint)
	if err != nil {
		return nil, nil, err
	}
	encoded, err := EncodeResponse(dst, resp)
	if err != nil {
		return nil, nil, err
	}
	return encoded, resp, nil
}

// DecodeResponse parses a non-streaming provider JSON response into CanonicalResponse.
func DecodeResponse(srcProto Kind, rawBody []byte, modelHint string) (*CanonicalResponse, error) {
	src := NormalizeKind(string(srcProto))
	payload, err := decodeJSONObjectWithNumbers(rawBody)
	if err != nil {
		return nil, fmt.Errorf("invalid %s JSON response: %w", src, err)
	}
	switch src {
	case KindOpenAI:
		return decodeOpenAIResponse(payload, modelHint)
	case KindAnthropic:
		return decodeAnthropicResponse(payload, modelHint)
	case KindGemini:
		return decodeGeminiResponse(payload, modelHint)
	default:
		return nil, fmt.Errorf("unsupported response source protocol %q", srcProto)
	}
}

// EncodeResponse serializes a CanonicalResponse into dstProto JSON format.
func EncodeResponse(dstProto Kind, resp *CanonicalResponse) ([]byte, error) {
	if resp == nil {
		return nil, fmt.Errorf("canonical response is nil")
	}
	dst := NormalizeKind(string(dstProto))
	var out map[string]any
	switch dst {
	case KindAnthropic:
		out = encodeAnthropicResponse(resp)
	case KindOpenAI:
		out = encodeOpenAIResponse(resp)
	case KindGemini:
		out = encodeGeminiResponse(resp)
	case KindResponses:
		out = encodeResponsesResponse(resp)
	default:
		return nil, fmt.Errorf("unsupported response target protocol %q", dstProto)
	}
	return marshalJSONNoEscape(out)
}

// ==================== Request Decoders ====================

func decodeAnthropicRequest(payload map[string]any, dst Kind, strictCross bool) (*CanonicalRequest, error) {
	req := &CanonicalRequest{
		Model:  asString(payload["model"]),
		Stream: asBool(payload["stream"]),
	}
	if v, ok := asInt(payload["max_tokens"]); ok && v > 0 {
		req.MaxTokens = &v
	}
	if v, ok := asFloat64(payload["temperature"]); ok {
		req.Temperature = &v
	}
	if v, ok := asFloat64(payload["top_p"]); ok {
		req.TopP = &v
	}
	req.Stop = asStringSlice(payload["stop_sequences"])
	if thinkingObj, ok := payload["thinking"].(map[string]any); ok {
		if strings.EqualFold(asString(thinkingObj["type"]), "enabled") {
			if budget, okB := asInt(thinkingObj["budget_tokens"]); okB && budget > 0 {
				req.ThinkingBudget = &budget
			}
		}
	}

	// System prompt (string or block array)
	switch sys := payload["system"].(type) {
	case string:
		if sys != "" {
			req.System = append(req.System, sys)
		}
	case []any:
		for _, item := range sys {
			bm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			bType := strings.ToLower(strings.TrimSpace(asString(bm["type"])))
			if strictCross && bType == "document" {
				return nil, &UnsupportedFeatureError{
					SourceProtocol: KindAnthropic,
					TargetProtocol: dst,
					Feature:        "document",
					Detail:         "Anthropic document (PDF) blocks cannot be faithfully translated",
				}
			}
			if strictCross && bType != "" && bType != "text" {
				return nil, &UnsupportedFeatureError{
					SourceProtocol: KindAnthropic,
					TargetProtocol: dst,
					Feature:        bType,
					Detail:         fmt.Sprintf("Anthropic system block type %q cannot be faithfully translated", bType),
				}
			}
			if txt := asString(bm["text"]); txt != "" {
				req.System = append(req.System, txt)
			}
		}
	}

	// Tools
	if rawTools, ok := payload["tools"].([]any); ok {
		for _, item := range rawTools {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			tType := strings.ToLower(strings.TrimSpace(asString(tm["type"])))
			if strictCross && (tType == "computer" || tType == "computer_use" || strings.HasPrefix(tType, "computer_")) {
				return nil, &UnsupportedFeatureError{
					SourceProtocol: KindAnthropic,
					TargetProtocol: dst,
					Feature:        "computer_use",
					Detail:         "Anthropic computer_use tools cannot be faithfully translated",
				}
			}
			if strictCross && (tType == "web_search" || strings.HasPrefix(tType, "web_search_")) {
				return nil, &UnsupportedFeatureError{
					SourceProtocol: KindAnthropic,
					TargetProtocol: dst,
					Feature:        "server_tool_use",
					Detail:         "Anthropic built-in web_search server tools cannot be faithfully translated",
				}
			}
			if strictCross && tType != "" && tType != "custom" {
				return nil, &UnsupportedFeatureError{
					SourceProtocol: KindAnthropic,
					TargetProtocol: dst,
					Feature:        tType,
					Detail:         fmt.Sprintf("Anthropic built-in tool type %q cannot be faithfully translated", tType),
				}
			}
			name := strings.TrimSpace(asString(tm["name"]))
			if name == "" {
				continue
			}
			params, _ := tm["input_schema"].(map[string]any)
			req.Tools = append(req.Tools, CanonicalTool{
				Name:        name,
				Description: asString(tm["description"]),
				Parameters:  cloneSchemaMap(params),
			})
		}
	}

	// Tool choice
	if tc, ok := payload["tool_choice"].(map[string]any); ok {
		switch strings.ToLower(strings.TrimSpace(asString(tc["type"]))) {
		case "auto":
			req.ToolChoice = &CanonicalToolChoice{Mode: "auto"}
		case "any":
			req.ToolChoice = &CanonicalToolChoice{Mode: "required"}
		case "none":
			req.ToolChoice = &CanonicalToolChoice{Mode: "none"}
		case "tool":
			if name := strings.TrimSpace(asString(tc["name"])); name != "" {
				req.ToolChoice = &CanonicalToolChoice{Mode: "tool", Name: name}
			}
		}
	}

	// Messages
	toolNamesByID := make(map[string]string)
	callSeq := 0
	if rawMsgs, ok := payload["messages"].([]any); ok {
		for _, rawMsg := range rawMsgs {
			mm, ok := rawMsg.(map[string]any)
			if !ok {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(asString(mm["role"])))
			if role == "" {
				role = "user"
			}
			msg := CanonicalMessage{Role: role}
			switch content := mm["content"].(type) {
			case string:
				if content != "" {
					msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartText, Text: content})
				}
			case []any:
				for _, rawBlock := range content {
					bm, ok := rawBlock.(map[string]any)
					if !ok {
						continue
					}
					bType := strings.ToLower(strings.TrimSpace(asString(bm["type"])))
					switch bType {
					case "document":
						if strictCross {
							return nil, &UnsupportedFeatureError{
								SourceProtocol: KindAnthropic,
								TargetProtocol: dst,
								Feature:        "document",
								Detail:         "Anthropic document (PDF) content blocks cannot be faithfully translated",
							}
						}
					case "server_tool_use":
						if strictCross {
							return nil, &UnsupportedFeatureError{
								SourceProtocol: KindAnthropic,
								TargetProtocol: dst,
								Feature:        "server_tool_use",
								Detail:         "Anthropic server_tool_use blocks cannot be faithfully translated",
							}
						}
					case "web_search_tool_result":
						if strictCross {
							return nil, &UnsupportedFeatureError{
								SourceProtocol: KindAnthropic,
								TargetProtocol: dst,
								Feature:        "web_search_tool_result",
								Detail:         "Anthropic web_search_tool_result blocks cannot be faithfully translated",
							}
						}
					case "redacted_thinking":
						if strictCross {
							return nil, &UnsupportedFeatureError{
								SourceProtocol: KindAnthropic,
								TargetProtocol: dst,
								Feature:        "redacted_thinking",
								Detail:         "Anthropic redacted_thinking encrypted blocks cannot be faithfully translated",
							}
						}
					case "text":
						msg.Parts = append(msg.Parts, CanonicalPart{
							Kind: PartText,
							Text: asString(bm["text"]),
						})
					case "thinking":
						thinkingTxt := asString(bm["thinking"])
						if thinkingTxt == "" {
							thinkingTxt = asString(bm["text"])
						}
						sig := strings.TrimSpace(asString(bm["signature"]))
						if thinkingTxt != "" {
							msg.Parts = append(msg.Parts, CanonicalPart{
								Kind:      PartThinking,
								Thinking:  thinkingTxt,
								Signature: sig,
							})
						}
					case "image":
						if strictCross {
							if src, okS := bm["source"].(map[string]any); okS {
								srcType := strings.ToLower(strings.TrimSpace(asString(src["type"])))
								if srcType == "file" || (srcType != "" && srcType != "base64" && srcType != "url") {
									return nil, &UnsupportedFeatureError{
										SourceProtocol: KindAnthropic,
										TargetProtocol: dst,
										Feature:        "image.source." + srcType,
										Detail:         fmt.Sprintf("Anthropic image source type %q cannot be faithfully translated", srcType),
									}
								}
							}
						}
						if img := parseAnthropicImageBlock(bm); img != nil {
							msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartImage, Image: img})
						}
					case "tool_use":
						callSeq++
						id := strings.TrimSpace(asString(bm["id"]))
						if id == "" {
							id = fmt.Sprintf("call_%d", callSeq)
						}
						name := strings.TrimSpace(asString(bm["name"]))
						toolNamesByID[id] = name
						argsStr := marshalToolArguments(bm["input"])
						msg.Parts = append(msg.Parts, CanonicalPart{
							Kind: PartToolCall,
							ToolCall: &CanonicalToolCall{
								ID:        id,
								Name:      name,
								Arguments: argsStr,
							},
						})
					case "tool_result":
						callID := strings.TrimSpace(asString(bm["tool_use_id"]))
						resContent, err := extractAnthropicToolResultContent(bm["content"], dst, strictCross)
						if err != nil {
							return nil, err
						}
						fnName := toolNamesByID[callID]
						if fnName == "" {
							fnName = "tool"
						}
						msg.Parts = append(msg.Parts, CanonicalPart{
							Kind: PartToolResult,
							ToolResult: &CanonicalToolResult{
								CallID:  callID,
								Name:    fnName,
								Content: resContent,
								IsError: asBool(bm["is_error"]),
							},
						})
					default:
						if strictCross {
							feat := bType
							if feat == "" {
								feat = "unknown_block"
							}
							return nil, &UnsupportedFeatureError{
								SourceProtocol: KindAnthropic,
								TargetProtocol: dst,
								Feature:        feat,
								Detail:         fmt.Sprintf("Anthropic content block type %q cannot be faithfully translated", feat),
							}
						}
						if txt := asString(bm["text"]); txt != "" {
							msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartText, Text: txt})
						}
					}
				}
			}
			if len(msg.Parts) > 0 {
				req.Messages = append(req.Messages, msg)
			}
		}
	}
	return req, nil
}

func extractAnthropicToolResultContent(raw any, dst Kind, strictCross bool) (string, error) {
	switch v := raw.(type) {
	case string:
		return v, nil
	case []any:
		var parts []string
		for _, item := range v {
			bm, ok := item.(map[string]any)
			if !ok {
				if strictCross {
					return "", &UnsupportedFeatureError{
						SourceProtocol: KindAnthropic,
						TargetProtocol: dst,
						Feature:        "tool_result_block",
						Detail:         "Anthropic non-object entry inside tool_result content cannot be faithfully translated",
					}
				}
				continue
			}
			bType := strings.ToLower(strings.TrimSpace(asString(bm["type"])))
			if strictCross && bType == "document" {
				return "", &UnsupportedFeatureError{
					SourceProtocol: KindAnthropic,
					TargetProtocol: dst,
					Feature:        "document",
					Detail:         "Anthropic document (PDF) block inside tool_result cannot be faithfully translated",
				}
			}
			if strictCross && bType != "" && bType != "text" {
				return "", &UnsupportedFeatureError{
					SourceProtocol: KindAnthropic,
					TargetProtocol: dst,
					Feature:        bType,
					Detail:         fmt.Sprintf("Anthropic non-text %q block inside tool_result cannot be faithfully translated", bType),
				}
			}
			if strictCross && bType == "" {
				if _, hasText := bm["text"].(string); !hasText {
					return "", &UnsupportedFeatureError{
						SourceProtocol: KindAnthropic,
						TargetProtocol: dst,
						Feature:        "tool_result_block",
						Detail:         "Anthropic non-text block inside tool_result cannot be faithfully translated",
					}
				}
			}
			if txt := asString(bm["text"]); txt != "" {
				parts = append(parts, txt)
			} else if !strictCross {
				if encoded, err := marshalJSONNoEscape(bm); err == nil {
					parts = append(parts, string(encoded))
				}
			}
		}
		return strings.Join(parts, "\n"), nil
	case nil:
		return "", nil
	default:
		b, err := marshalJSONNoEscape(v)
		if err != nil {
			return "", nil
		}
		return string(b), nil
	}
}

func parseAnthropicImageBlock(bm map[string]any) *CanonicalImage {
	src, ok := bm["source"].(map[string]any)
	if !ok {
		return nil
	}
	srcType := strings.ToLower(strings.TrimSpace(asString(src["type"])))
	switch srcType {
	case "base64":
		media := strings.TrimSpace(asString(src["media_type"]))
		if media == "" {
			media = "image/png"
		}
		data := strings.TrimSpace(asString(src["data"]))
		if data == "" {
			return nil
		}
		return &CanonicalImage{
			MediaType: media,
			Base64:    data,
			URL:       "data:" + media + ";base64," + data,
		}
	case "url":
		u := strings.TrimSpace(asString(src["url"]))
		if u == "" {
			return nil
		}
		return &CanonicalImage{URL: u}
	default:
		return nil
	}
}

func decodeOpenAIRequest(payload map[string]any, dst Kind, strictCross bool) (*CanonicalRequest, error) {
	req := &CanonicalRequest{
		Model:  asString(payload["model"]),
		Stream: asBool(payload["stream"]),
	}
	if v, ok := asInt(payload["max_completion_tokens"]); ok && v > 0 {
		req.MaxTokens = &v
	} else if v, ok := asInt(payload["max_tokens"]); ok && v > 0 {
		req.MaxTokens = &v
	}
	if v, ok := asFloat64(payload["temperature"]); ok {
		req.Temperature = &v
	}
	if v, ok := asFloat64(payload["top_p"]); ok {
		req.TopP = &v
	}
	switch stopVal := payload["stop"].(type) {
	case string:
		if stopVal != "" {
			req.Stop = []string{stopVal}
		}
	case []any:
		req.Stop = asStringSlice(stopVal)
	}

	// Tools
	if rawTools, ok := payload["tools"].([]any); ok {
		for _, item := range rawTools {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			fn, _ := tm["function"].(map[string]any)
			if fn == nil {
				fn = tm
			}
			name := strings.TrimSpace(asString(fn["name"]))
			if name == "" {
				continue
			}
			params, _ := fn["parameters"].(map[string]any)
			var strictPtr *bool
			if b, okB := fn["strict"].(bool); okB {
				strictPtr = &b
			}
			req.Tools = append(req.Tools, CanonicalTool{
				Name:        name,
				Description: asString(fn["description"]),
				Parameters:  cloneSchemaMap(params),
				Strict:      strictPtr,
			})
		}
	}

	// Tool choice
	switch tc := payload["tool_choice"].(type) {
	case string:
		switch strings.ToLower(strings.TrimSpace(tc)) {
		case "auto", "none", "required":
			req.ToolChoice = &CanonicalToolChoice{Mode: strings.ToLower(strings.TrimSpace(tc))}
		}
	case map[string]any:
		if fn, ok := tc["function"].(map[string]any); ok {
			if name := strings.TrimSpace(asString(fn["name"])); name != "" {
				req.ToolChoice = &CanonicalToolChoice{Mode: "tool", Name: name}
			}
		} else if name := strings.TrimSpace(asString(tc["name"])); name != "" {
			req.ToolChoice = &CanonicalToolChoice{Mode: "tool", Name: name}
		}
	}

	// Messages
	toolNamesByID := make(map[string]string)
	callSeq := 0
	if rawMsgs, ok := payload["messages"].([]any); ok {
		for _, rawMsg := range rawMsgs {
			mm, ok := rawMsg.(map[string]any)
			if !ok {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(asString(mm["role"])))
			switch role {
			case "system", "developer":
				if txt := extractOpenAITextContent(mm["content"]); txt != "" {
					req.System = append(req.System, txt)
				}
			case "user":
				msg := CanonicalMessage{Role: "user"}
				switch content := mm["content"].(type) {
				case string:
					if content != "" {
						msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartText, Text: content})
					}
				case []any:
					for _, rawPart := range content {
						pm, ok := rawPart.(map[string]any)
						if !ok {
							continue
						}
						pType := strings.ToLower(strings.TrimSpace(asString(pm["type"])))
						switch pType {
						case "text", "input_text":
							msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartText, Text: asString(pm["text"])})
						case "image_url":
							if img := parseOpenAIImagePart(pm); img != nil {
								msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartImage, Image: img})
							}
						case "file":
							if strictCross {
								return nil, &UnsupportedFeatureError{
									SourceProtocol: KindOpenAI,
									TargetProtocol: dst,
									Feature:        "file",
									Detail:         "OpenAI Chat file attachment blocks cannot be faithfully translated",
								}
							}
						case "input_audio":
							if strictCross {
								return nil, &UnsupportedFeatureError{
									SourceProtocol: KindOpenAI,
									TargetProtocol: dst,
									Feature:        "input_audio",
									Detail:         "OpenAI Chat input_audio content parts cannot be faithfully translated",
								}
							}
						}
					}
				}
				if len(msg.Parts) > 0 {
					req.Messages = append(req.Messages, msg)
				}
			case "assistant":
				if strictCross && mm["audio"] != nil {
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindOpenAI,
						TargetProtocol: dst,
						Feature:        "assistant.audio",
						Detail:         "OpenAI Chat assistant.audio references cannot be faithfully translated",
					}
				}
				msg := CanonicalMessage{Role: "assistant"}
				reasoning := asString(mm["reasoning_content"])
				if reasoning == "" {
					reasoning = asString(mm["reasoning"])
				}
				if reasoning != "" {
					msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartThinking, Thinking: reasoning})
				}
				if txt := extractOpenAITextContent(mm["content"]); txt != "" {
					msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartText, Text: txt})
				}
				if tcs, ok := mm["tool_calls"].([]any); ok {
					for _, rawTC := range tcs {
						tcm, ok := rawTC.(map[string]any)
						if !ok {
							continue
						}
						callSeq++
						id := strings.TrimSpace(asString(tcm["id"]))
						if id == "" {
							id = fmt.Sprintf("call_%d", callSeq)
						}
						fn, _ := tcm["function"].(map[string]any)
						name := strings.TrimSpace(asString(fn["name"]))
						args := asString(fn["arguments"])
						if strings.TrimSpace(args) == "" {
							args = "{}"
						}
						toolNamesByID[id] = name
						msg.Parts = append(msg.Parts, CanonicalPart{
							Kind: PartToolCall,
							ToolCall: &CanonicalToolCall{
								ID:        id,
								Name:      name,
								Arguments: args,
							},
						})
					}
				}
				if len(msg.Parts) > 0 {
					req.Messages = append(req.Messages, msg)
				}
			case "tool":
				callID := strings.TrimSpace(asString(mm["tool_call_id"]))
				name := strings.TrimSpace(asString(mm["name"]))
				if name == "" {
					name = toolNamesByID[callID]
				}
				if name == "" {
					name = "tool"
				}
				content, err := extractOpenAIToolContent(mm["content"], dst, strictCross)
				if err != nil {
					return nil, err
				}
				req.Messages = append(req.Messages, CanonicalMessage{
					Role: "tool",
					Parts: []CanonicalPart{{
						Kind: PartToolResult,
						ToolResult: &CanonicalToolResult{
							CallID:  callID,
							Name:    name,
							Content: content,
						},
					}},
				})
			}
		}
	}
	return req, nil
}

func extractOpenAIToolContent(raw any, dst Kind, strictCross bool) (string, error) {
	switch v := raw.(type) {
	case string:
		return v, nil
	case []any:
		var parts []string
		for _, item := range v {
			pm, ok := item.(map[string]any)
			if !ok {
				if strictCross {
					return "", &UnsupportedFeatureError{
						SourceProtocol: KindOpenAI,
						TargetProtocol: dst,
						Feature:        "tool_content",
						Detail:         "OpenAI Chat non-object entry inside role:tool content cannot be faithfully translated",
					}
				}
				continue
			}
			pType := strings.ToLower(strings.TrimSpace(asString(pm["type"])))
			if strictCross {
				isTextType := pType == "text" || pType == "input_text" || pType == "output_text"
				_, hasText := pm["text"].(string)
				if !isTextType && !(pType == "" && hasText) {
					feat := pType
					if feat == "" {
						switch {
						case pm["file"] != nil:
							feat = "file"
						case pm["image_url"] != nil:
							feat = "image_url"
						case pm["input_audio"] != nil:
							feat = "input_audio"
						default:
							feat = "tool_content"
						}
					}
					return "", &UnsupportedFeatureError{
						SourceProtocol: KindOpenAI,
						TargetProtocol: dst,
						Feature:        feat,
						Detail:         fmt.Sprintf("OpenAI Chat non-text %q block inside role:tool content cannot be faithfully translated", feat),
					}
				}
			}
			if txt := asString(pm["text"]); txt != "" {
				parts = append(parts, txt)
			}
		}
		return strings.Join(parts, "\n"), nil
	case nil:
		return "", nil
	default:
		if strictCross {
			return "", &UnsupportedFeatureError{
				SourceProtocol: KindOpenAI,
				TargetProtocol: dst,
				Feature:        "tool_content",
				Detail:         "OpenAI Chat non-text role:tool content cannot be faithfully translated",
			}
		}
		return "", nil
	}
}

func extractOpenAITextContent(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case []any:
		var parts []string
		for _, item := range v {
			pm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if txt := asString(pm["text"]); txt != "" {
				parts = append(parts, txt)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func parseOpenAIImagePart(pm map[string]any) *CanonicalImage {
	var rawURL string
	switch iu := pm["image_url"].(type) {
	case string:
		rawURL = strings.TrimSpace(iu)
	case map[string]any:
		rawURL = strings.TrimSpace(asString(iu["url"]))
	}
	if rawURL == "" {
		rawURL = strings.TrimSpace(asString(pm["url"]))
	}
	if rawURL == "" {
		return nil
	}
	img := &CanonicalImage{URL: rawURL}
	if strings.HasPrefix(rawURL, "data:") {
		if semi := strings.Index(rawURL, ";base64,"); semi > len("data:") {
			img.MediaType = rawURL[len("data:"):semi]
			img.Base64 = rawURL[semi+len(";base64,"):]
		}
	}
	return img
}

func decodeGeminiRequest(payload map[string]any, dst Kind, strictCross bool, opts TranslateRequestOptions) (*CanonicalRequest, error) {
	if strictCross {
		if cc := strings.TrimSpace(asString(firstAny(payload, "cachedContent", "cached_content"))); cc != "" {
			return nil, &UnsupportedFeatureError{
				SourceProtocol: KindGemini,
				TargetProtocol: dst,
				Feature:        "cachedContent",
				Detail:         "Gemini cachedContent references cannot be faithfully translated",
			}
		}
	}
	model := GeminiAdapter{}.ExtractModel(payload, opts.RequestPath)
	req := &CanonicalRequest{
		Model:  model,
		Stream: opts.StreamHint || IsGeminiStreamGeneratePath(opts.RequestPath),
	}

	// System instruction (camelCase or snake_case)
	for _, sysKey := range []string{"systemInstruction", "system_instruction"} {
		if sysObj, ok := payload[sysKey].(map[string]any); ok {
			if parts, okP := sysObj["parts"].([]any); okP {
				for _, rp := range parts {
					pm, okM := rp.(map[string]any)
					if !okM {
						continue
					}
					if err := checkGeminiUnsupportedPart(pm, dst, strictCross); err != nil {
						return nil, err
					}
					if strictCross {
						if pm["inlineData"] != nil || pm["inline_data"] != nil {
							return nil, &UnsupportedFeatureError{
								SourceProtocol: KindGemini,
								TargetProtocol: dst,
								Feature:        "systemInstruction.inlineData",
								Detail:         "Gemini inlineData inside systemInstruction cannot be faithfully translated",
							}
						}
						if pm["fileData"] != nil || pm["file_data"] != nil {
							return nil, &UnsupportedFeatureError{
								SourceProtocol: KindGemini,
								TargetProtocol: dst,
								Feature:        "systemInstruction.fileData",
								Detail:         "Gemini fileData inside systemInstruction cannot be faithfully translated",
							}
						}
					}
					if txt := asString(pm["text"]); txt != "" {
						req.System = append(req.System, txt)
					}
				}
			}
		}
	}

	// Generation config
	genCfg := firstMap(payload, "generationConfig", "generation_config")
	if genCfg != nil {
		if v, ok := asFloat64(genCfg["temperature"]); ok {
			req.Temperature = &v
		}
		if v, ok := asFloat64(firstAny(genCfg, "topP", "top_p")); ok {
			req.TopP = &v
		}
		if v, ok := asInt(firstAny(genCfg, "maxOutputTokens", "max_output_tokens")); ok && v > 0 {
			req.MaxTokens = &v
		}
		if stops := asStringSlice(firstAny(genCfg, "stopSequences", "stop_sequences")); len(stops) > 0 {
			req.Stop = stops
		}
		if tc := firstMap(genCfg, "thinkingConfig", "thinking_config"); tc != nil {
			if b, ok := asInt(firstAny(tc, "thinkingBudget", "thinking_budget")); ok && b > 0 {
				req.ThinkingBudget = &b
			}
		}
	}

	// Tools
	if rawTools, ok := payload["tools"].([]any); ok {
		for _, item := range rawTools {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if strictCross {
				if err := checkGeminiUnsupportedTool(tm, dst); err != nil {
					return nil, err
				}
			}
			decls, _ := firstAny(tm, "functionDeclarations", "function_declarations").([]any)
			for _, rd := range decls {
				dm, okD := rd.(map[string]any)
				if !okD {
					continue
				}
				name := strings.TrimSpace(asString(dm["name"]))
				if name == "" {
					continue
				}
				params, _ := firstAny(dm, "parameters", "parametersJsonSchema", "parameters_json_schema").(map[string]any)
				req.Tools = append(req.Tools, CanonicalTool{
					Name:        name,
					Description: asString(dm["description"]),
					Parameters:  normalizeGeminiSchemaToStandard(params),
				})
			}
		}
	}

	// Tool config
	if toolCfg := firstMap(payload, "toolConfig", "tool_config"); toolCfg != nil {
		if fcc := firstMap(toolCfg, "functionCallingConfig", "function_calling_config"); fcc != nil {
			mode := strings.ToUpper(strings.TrimSpace(asString(fcc["mode"])))
			allowed := asStringSlice(firstAny(fcc, "allowedFunctionNames", "allowed_function_names"))
			switch mode {
			case "AUTO":
				req.ToolChoice = &CanonicalToolChoice{Mode: "auto"}
			case "NONE":
				req.ToolChoice = &CanonicalToolChoice{Mode: "none"}
			case "ANY":
				if len(allowed) == 1 {
					req.ToolChoice = &CanonicalToolChoice{Mode: "tool", Name: allowed[0]}
				} else {
					req.ToolChoice = &CanonicalToolChoice{Mode: "required"}
				}
			}
		}
	}

	// Contents
	pendingIDsByName := make(map[string][]string)
	callSeq := 0
	if contents, ok := payload["contents"].([]any); ok {
		for _, rawItem := range contents {
			cm, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			rawRole := strings.ToLower(strings.TrimSpace(asString(cm["role"])))
			role := "user"
			if rawRole == "model" || rawRole == "assistant" {
				role = "assistant"
			}
			msg := CanonicalMessage{Role: role}
			parts, _ := cm["parts"].([]any)
			for _, rawPart := range parts {
				pm, ok := rawPart.(map[string]any)
				if !ok {
					continue
				}
				if err := checkGeminiUnsupportedPart(pm, dst, strictCross); err != nil {
					return nil, err
				}
				if fc := firstMap(pm, "functionCall", "function_call"); fc != nil {
					if strictCross && strings.TrimSpace(asString(firstAny(fc, "thoughtSignature", "thought_signature"))) != "" {
						return nil, &UnsupportedFeatureError{
							SourceProtocol: KindGemini,
							TargetProtocol: dst,
							Feature:        "thoughtSignature",
							Detail:         "Gemini thoughtSignature inside functionCall cannot be faithfully translated",
						}
					}
					callSeq++
					name := strings.TrimSpace(asString(fc["name"]))
					id := strings.TrimSpace(asString(fc["id"]))
					if id == "" {
						id = fmt.Sprintf("call_%d", callSeq)
					}
					pendingIDsByName[name] = append(pendingIDsByName[name], id)
					msg.Parts = append(msg.Parts, CanonicalPart{
						Kind: PartToolCall,
						ToolCall: &CanonicalToolCall{
							ID:        id,
							Name:      name,
							Arguments: marshalToolArguments(fc["args"]),
						},
					})
					continue
				}
				if fr := firstMap(pm, "functionResponse", "function_response"); fr != nil {
					if strictCross {
						if strings.TrimSpace(asString(firstAny(fr, "thoughtSignature", "thought_signature"))) != "" {
							return nil, &UnsupportedFeatureError{
								SourceProtocol: KindGemini,
								TargetProtocol: dst,
								Feature:        "thoughtSignature",
								Detail:         "Gemini thoughtSignature inside functionResponse cannot be faithfully translated",
							}
						}
						if frParts, okP := fr["parts"].([]any); okP && len(frParts) > 0 {
							for _, nestedRaw := range frParts {
								if nestedMap, okNM := nestedRaw.(map[string]any); okNM {
									if err := checkGeminiUnsupportedPart(nestedMap, dst, strictCross); err != nil {
										return nil, err
									}
								}
							}
							return nil, &UnsupportedFeatureError{
								SourceProtocol: KindGemini,
								TargetProtocol: dst,
								Feature:        "functionResponse.parts",
								Detail:         "Gemini multimodal functionResponse.parts cannot be faithfully translated",
							}
						}
					}
					name := strings.TrimSpace(asString(fr["name"]))
					id := strings.TrimSpace(asString(fr["id"]))
					if id == "" {
						if q := pendingIDsByName[name]; len(q) > 0 {
							id = q[0]
							pendingIDsByName[name] = q[1:]
						} else {
							callSeq++
							id = fmt.Sprintf("call_%d", callSeq)
						}
					}
					contentStr, isErr := extractGeminiFunctionResponseText(fr["response"])
					msg.Parts = append(msg.Parts, CanonicalPart{
						Kind: PartToolResult,
						ToolResult: &CanonicalToolResult{
							CallID:  id,
							Name:    name,
							Content: contentStr,
							IsError: isErr,
						},
					})
					continue
				}
				if inline := firstMap(pm, "inlineData", "inline_data"); inline != nil {
					mime := strings.TrimSpace(asString(firstAny(inline, "mimeType", "mime_type")))
					data := strings.TrimSpace(asString(inline["data"]))
					if strings.HasPrefix(strings.ToLower(mime), "image/") && data != "" {
						msg.Parts = append(msg.Parts, CanonicalPart{
							Kind: PartImage,
							Image: &CanonicalImage{
								MediaType: mime,
								Base64:    data,
								URL:       "data:" + mime + ";base64," + data,
							},
						})
						continue
					}
					if strictCross {
						return nil, &UnsupportedFeatureError{
							SourceProtocol: KindGemini,
							TargetProtocol: dst,
							Feature:        "inlineData",
							Detail:         fmt.Sprintf("Gemini non-image inlineData (%s) cannot be faithfully translated", mime),
						}
					}
				}
				if (pm["fileData"] != nil || pm["file_data"] != nil) && strictCross {
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindGemini,
						TargetProtocol: dst,
						Feature:        "fileData",
						Detail:         "Gemini fileData URI references cannot be faithfully translated",
					}
				}
				if asBool(pm["thought"]) {
					if txt := asString(pm["text"]); txt != "" {
						msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartThinking, Thinking: txt})
					}
					continue
				}
				if txt, okT := pm["text"].(string); okT {
					msg.Parts = append(msg.Parts, CanonicalPart{Kind: PartText, Text: txt})
				}
			}
			if len(msg.Parts) > 0 {
				req.Messages = append(req.Messages, msg)
			}
		}
	}
	return req, nil
}

func checkGeminiUnsupportedTool(tm map[string]any, dst Kind) error {
	if tm == nil {
		return nil
	}
	if tm["codeExecution"] != nil || tm["code_execution"] != nil {
		return &UnsupportedFeatureError{
			SourceProtocol: KindGemini,
			TargetProtocol: dst,
			Feature:        "executableCode",
			Detail:         "Gemini codeExecution tools cannot be faithfully translated",
		}
	}
	if tm["googleSearch"] != nil || tm["google_search"] != nil {
		return &UnsupportedFeatureError{
			SourceProtocol: KindGemini,
			TargetProtocol: dst,
			Feature:        "googleSearch",
			Detail:         "Gemini googleSearch tools cannot be faithfully translated",
		}
	}
	if tm["googleSearchRetrieval"] != nil || tm["google_search_retrieval"] != nil {
		return &UnsupportedFeatureError{
			SourceProtocol: KindGemini,
			TargetProtocol: dst,
			Feature:        "googleSearchRetrieval",
			Detail:         "Gemini googleSearchRetrieval tools cannot be faithfully translated",
		}
	}
	if tm["urlContext"] != nil || tm["url_context"] != nil {
		return &UnsupportedFeatureError{
			SourceProtocol: KindGemini,
			TargetProtocol: dst,
			Feature:        "urlContext",
			Detail:         "Gemini urlContext tools cannot be faithfully translated",
		}
	}
	if tm["computerUse"] != nil || tm["computer_use"] != nil {
		return &UnsupportedFeatureError{
			SourceProtocol: KindGemini,
			TargetProtocol: dst,
			Feature:        "computerUse",
			Detail:         "Gemini computerUse tools cannot be faithfully translated",
		}
	}
	for k, v := range tm {
		if v == nil || k == "functionDeclarations" || k == "function_declarations" {
			continue
		}
		return &UnsupportedFeatureError{
			SourceProtocol: KindGemini,
			TargetProtocol: dst,
			Feature:        k,
			Detail:         fmt.Sprintf("Gemini non-function tool %q cannot be faithfully translated", k),
		}
	}
	return nil
}

func checkGeminiUnsupportedPart(pm map[string]any, dst Kind, strictCross bool) error {
	if !strictCross || pm == nil {
		return nil
	}
	if sig := strings.TrimSpace(asString(firstAny(pm, "thoughtSignature", "thought_signature"))); sig != "" {
		return &UnsupportedFeatureError{
			SourceProtocol: KindGemini,
			TargetProtocol: dst,
			Feature:        "thoughtSignature",
			Detail:         "Gemini signed thoughtSignature parts cannot be faithfully translated",
		}
	}
	if pm["executableCode"] != nil || pm["executable_code"] != nil {
		return &UnsupportedFeatureError{
			SourceProtocol: KindGemini,
			TargetProtocol: dst,
			Feature:        "executableCode",
			Detail:         "Gemini executableCode parts cannot be faithfully translated",
		}
	}
	if pm["codeExecutionResult"] != nil || pm["code_execution_result"] != nil {
		return &UnsupportedFeatureError{
			SourceProtocol: KindGemini,
			TargetProtocol: dst,
			Feature:        "codeExecutionResult",
			Detail:         "Gemini codeExecutionResult parts cannot be faithfully translated",
		}
	}
	return nil
}

func extractGeminiFunctionResponseText(raw any) (string, bool) {
	switch v := raw.(type) {
	case string:
		return v, false
	case map[string]any:
		if errStr, ok := v["error"].(string); ok && len(v) == 1 {
			return errStr, true
		}
		if outStr, ok := v["output"].(string); ok && len(v) == 1 {
			return outStr, false
		}
		if resStr, ok := v["result"].(string); ok && len(v) == 1 {
			return resStr, false
		}
		b, err := marshalJSONNoEscape(v)
		if err != nil {
			return "", false
		}
		return string(b), false
	case nil:
		return "", false
	default:
		b, err := marshalJSONNoEscape(v)
		if err != nil {
			return "", false
		}
		return string(b), false
	}
}

func decodeResponsesRequest(payload map[string]any, dst Kind, strictCross bool) (*CanonicalRequest, error) {
	if strictCross && strings.TrimSpace(asString(payload["previous_response_id"])) != "" {
		return nil, &UnsupportedFeatureError{
			SourceProtocol: KindResponses,
			TargetProtocol: dst,
			Feature:        "previous_response_id",
			Detail:         "OpenAI Responses stateful previous_response_id chains cannot be faithfully translated",
		}
	}
	req := &CanonicalRequest{
		Model:  asString(payload["model"]),
		Stream: asBool(payload["stream"]),
	}
	if instr := asString(payload["instructions"]); instr != "" {
		req.System = append(req.System, instr)
	}
	if v, ok := asInt(payload["max_output_tokens"]); ok && v > 0 {
		req.MaxTokens = &v
	}
	if v, ok := asFloat64(payload["temperature"]); ok {
		req.Temperature = &v
	}
	if v, ok := asFloat64(payload["top_p"]); ok {
		req.TopP = &v
	}

	// Tools
	if rawTools, ok := payload["tools"].([]any); ok {
		for _, item := range rawTools {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			tType := strings.ToLower(strings.TrimSpace(asString(tm["type"])))
			if strictCross {
				switch tType {
				case "local_shell", "local_shell_call":
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        "local_shell_call",
						Detail:         "OpenAI Responses local_shell tools cannot be faithfully translated",
					}
				case "apply_patch", "apply_patch_call":
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        "apply_patch_call",
						Detail:         "OpenAI Responses apply_patch tools cannot be faithfully translated",
					}
				case "computer", "computer_use_preview", "computer_call":
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        "computer_call",
						Detail:         "OpenAI Responses computer_call tools cannot be faithfully translated",
					}
				default:
					if tType != "" && tType != "function" {
						return nil, &UnsupportedFeatureError{
							SourceProtocol: KindResponses,
							TargetProtocol: dst,
							Feature:        tType,
							Detail:         fmt.Sprintf("OpenAI Responses built-in tool type %q cannot be faithfully translated", tType),
						}
					}
				}
			}
			if tType != "" && tType != "function" {
				continue
			}
			fn := tm
			if nested, okF := tm["function"].(map[string]any); okF {
				fn = nested
			}
			name := strings.TrimSpace(asString(fn["name"]))
			if name == "" {
				continue
			}
			params, _ := fn["parameters"].(map[string]any)
			var strictPtr *bool
			if b, okB := fn["strict"].(bool); okB {
				strictPtr = &b
			}
			req.Tools = append(req.Tools, CanonicalTool{
				Name:        name,
				Description: asString(fn["description"]),
				Parameters:  cloneSchemaMap(params),
				Strict:      strictPtr,
			})
		}
	}

	// Tool choice
	switch tc := payload["tool_choice"].(type) {
	case string:
		switch strings.ToLower(strings.TrimSpace(tc)) {
		case "auto", "none", "required":
			req.ToolChoice = &CanonicalToolChoice{Mode: strings.ToLower(strings.TrimSpace(tc))}
		}
	case map[string]any:
		if name := strings.TrimSpace(asString(tc["name"])); name != "" {
			req.ToolChoice = &CanonicalToolChoice{Mode: "tool", Name: name}
		} else if fn, ok := tc["function"].(map[string]any); ok {
			if n := strings.TrimSpace(asString(fn["name"])); n != "" {
				req.ToolChoice = &CanonicalToolChoice{Mode: "tool", Name: n}
			}
		}
	}

	// Input
	toolNamesByID := make(map[string]string)
	callSeq := 0
	appendAssistantPart := func(part CanonicalPart) {
		if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == "assistant" {
			req.Messages[n-1].Parts = append(req.Messages[n-1].Parts, part)
			return
		}
		req.Messages = append(req.Messages, CanonicalMessage{
			Role:  "assistant",
			Parts: []CanonicalPart{part},
		})
	}

	switch input := payload["input"].(type) {
	case string:
		if input != "" {
			req.Messages = append(req.Messages, CanonicalMessage{
				Role:  "user",
				Parts: []CanonicalPart{{Kind: PartText, Text: input}},
			})
		}
	case []any:
		for _, rawItem := range input {
			im, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			iType := strings.ToLower(strings.TrimSpace(asString(im["type"])))
			switch iType {
			case "reasoning":
				if strictCross && strings.TrimSpace(asString(im["encrypted_content"])) != "" {
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        "reasoning.encrypted_content",
						Detail:         "OpenAI Responses reasoning.encrypted_content cannot be faithfully translated",
					}
				}
				if summary, okS := im["summary"].([]any); okS {
					var texts []string
					for _, rs := range summary {
						if sm, okM := rs.(map[string]any); okM {
							if txt := asString(sm["text"]); txt != "" {
								texts = append(texts, txt)
							}
						}
					}
					if joined := strings.Join(texts, "\n"); joined != "" {
						appendAssistantPart(CanonicalPart{Kind: PartThinking, Thinking: joined})
					}
				}
			case "local_shell_call", "local_shell_call_output":
				if strictCross {
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        "local_shell_call",
						Detail:         "OpenAI Responses local_shell_call items cannot be faithfully translated",
					}
				}
			case "apply_patch_call", "apply_patch_call_output":
				if strictCross {
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        "apply_patch_call",
						Detail:         "OpenAI Responses apply_patch_call items cannot be faithfully translated",
					}
				}
			case "computer_call", "computer_call_output":
				if strictCross {
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        "computer_call",
						Detail:         "OpenAI Responses computer_call items cannot be faithfully translated",
					}
				}
			case "function_call":
				callSeq++
				callID := strings.TrimSpace(asString(im["call_id"]))
				if callID == "" {
					callID = strings.TrimSpace(asString(im["id"]))
				}
				if callID == "" {
					callID = fmt.Sprintf("call_%d", callSeq)
				}
				name := strings.TrimSpace(asString(im["name"]))
				args := asString(im["arguments"])
				if strings.TrimSpace(args) == "" {
					args = "{}"
				}
				toolNamesByID[callID] = name
				appendAssistantPart(CanonicalPart{
					Kind: PartToolCall,
					ToolCall: &CanonicalToolCall{
						ID:        callID,
						Name:      name,
						Arguments: args,
					},
				})
			case "function_call_output":
				callID := strings.TrimSpace(asString(im["call_id"]))
				name := toolNamesByID[callID]
				if name == "" {
					name = "tool"
				}
				outStr := extractResponsesOutputText(im["output"])
				req.Messages = append(req.Messages, CanonicalMessage{
					Role: "tool",
					Parts: []CanonicalPart{{
						Kind: PartToolResult,
						ToolResult: &CanonicalToolResult{
							CallID:  callID,
							Name:    name,
							Content: outStr,
						},
					}},
				})
			case "", "message":
				role := strings.ToLower(strings.TrimSpace(asString(im["role"])))
				if role == "system" || role == "developer" {
					if txt := extractResponsesMessageText(im["content"]); txt != "" {
						req.System = append(req.System, txt)
					}
					continue
				}
				if role != "assistant" {
					role = "user"
				}
				parts, err := extractResponsesMessageParts(im["content"], dst, strictCross)
				if err != nil {
					return nil, err
				}
				if len(parts) > 0 {
					if role == "assistant" {
						for _, pt := range parts {
							appendAssistantPart(pt)
						}
					} else {
						req.Messages = append(req.Messages, CanonicalMessage{Role: role, Parts: parts})
					}
				}
			default:
				if strictCross {
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        iType,
						Detail:         fmt.Sprintf("OpenAI Responses input item type %q cannot be faithfully translated", iType),
					}
				}
			}
		}
	}
	return req, nil
}

func extractResponsesOutputText(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		b, err := marshalJSONNoEscape(v)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func extractResponsesMessageText(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case []any:
		var parts []string
		for _, item := range v {
			if pm, ok := item.(map[string]any); ok {
				if txt := asString(pm["text"]); txt != "" {
					parts = append(parts, txt)
				}
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func extractResponsesMessageParts(raw any, dst Kind, strictCross bool) ([]CanonicalPart, error) {
	switch v := raw.(type) {
	case string:
		if v == "" {
			return nil, nil
		}
		return []CanonicalPart{{Kind: PartText, Text: v}}, nil
	case []any:
		var out []CanonicalPart
		for _, item := range v {
			pm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			pType := strings.ToLower(strings.TrimSpace(asString(pm["type"])))
			switch pType {
			case "input_file":
				if strictCross {
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        "input_file",
						Detail:         "OpenAI Responses input_file attachments cannot be faithfully translated",
					}
				}
			case "input_audio":
				if strictCross {
					return nil, &UnsupportedFeatureError{
						SourceProtocol: KindResponses,
						TargetProtocol: dst,
						Feature:        "input_audio",
						Detail:         "OpenAI Responses input_audio parts cannot be faithfully translated",
					}
				}
			case "input_image", "image_url":
				if img := parseOpenAIImagePart(pm); img != nil {
					out = append(out, CanonicalPart{Kind: PartImage, Image: img})
				}
			case "text", "input_text", "output_text":
				out = append(out, CanonicalPart{Kind: PartText, Text: asString(pm["text"])})
			default:
				if txt := asString(pm["text"]); txt != "" {
					out = append(out, CanonicalPart{Kind: PartText, Text: txt})
				}
			}
		}
		return out, nil
	default:
		return nil, nil
	}
}

// ==================== Request Encoders ====================

func encodeOpenAIRequest(req *CanonicalRequest) map[string]any {
	out := map[string]any{
		"model": req.Model,
	}
	messages := make([]any, 0, len(req.Messages)+1)
	if len(req.System) > 0 {
		messages = append(messages, map[string]any{
			"role":    "system",
			"content": strings.Join(req.System, "\n\n"),
		})
	}
	for _, msg := range req.Messages {
		switch msg.Role {
		case "assistant":
			var (
				thinkingParts []string
				textParts     []string
				toolCalls     []any
			)
			for _, pt := range msg.Parts {
				switch pt.Kind {
				case PartThinking:
					if pt.Thinking != "" {
						thinkingParts = append(thinkingParts, pt.Thinking)
					}
				case PartText:
					textParts = append(textParts, pt.Text)
				case PartToolCall:
					if pt.ToolCall != nil {
						toolCalls = append(toolCalls, map[string]any{
							"id":   pt.ToolCall.ID,
							"type": "function",
							"function": map[string]any{
								"name":      pt.ToolCall.Name,
								"arguments": ensureJSONObjectString(pt.ToolCall.Arguments),
							},
						})
					}
				}
			}
			m := map[string]any{"role": "assistant"}
			if len(thinkingParts) > 0 {
				m["reasoning_content"] = strings.Join(thinkingParts, "\n")
			}
			joinedText := strings.Join(textParts, "")
			if joinedText != "" {
				m["content"] = joinedText
			} else if len(toolCalls) > 0 {
				m["content"] = nil
			} else {
				m["content"] = ""
			}
			if len(toolCalls) > 0 {
				m["tool_calls"] = toolCalls
			}
			messages = append(messages, m)
		default:
			// Split tool results into individual role:"tool" messages and any accompanying
			// user text/images into a role:"user" message (common in Anthropic multi-part user turns).
			var userParts []CanonicalPart
			for _, pt := range msg.Parts {
				if pt.Kind == PartToolResult && pt.ToolResult != nil {
					messages = append(messages, map[string]any{
						"role":         "tool",
						"tool_call_id": pt.ToolResult.CallID,
						"content":      pt.ToolResult.Content,
					})
					continue
				}
				userParts = append(userParts, pt)
			}
			if len(userParts) > 0 {
				hasImage := false
				for _, up := range userParts {
					if up.Kind == PartImage {
						hasImage = true
						break
					}
				}
				if !hasImage {
					var texts []string
					for _, up := range userParts {
						if up.Kind == PartText {
							texts = append(texts, up.Text)
						}
					}
					messages = append(messages, map[string]any{
						"role":    "user",
						"content": strings.Join(texts, "\n"),
					})
				} else {
					blocks := make([]any, 0, len(userParts))
					for _, up := range userParts {
						switch up.Kind {
						case PartText:
							blocks = append(blocks, map[string]any{"type": "text", "text": up.Text})
						case PartImage:
							if up.Image != nil {
								imgURL := up.Image.URL
								if imgURL == "" && up.Image.Base64 != "" {
									mt := up.Image.MediaType
									if mt == "" {
										mt = "image/png"
									}
									imgURL = "data:" + mt + ";base64," + up.Image.Base64
								}
								blocks = append(blocks, map[string]any{
									"type":      "image_url",
									"image_url": map[string]any{"url": imgURL},
								})
							}
						}
					}
					messages = append(messages, map[string]any{
						"role":    "user",
						"content": blocks,
					})
				}
			}
		}
	}
	out["messages"] = messages

	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			fn := map[string]any{
				"name":       t.Name,
				"parameters": ensureObjectSchema(t.Parameters),
			}
			if t.Description != "" {
				fn["description"] = t.Description
			}
			if t.Strict != nil {
				fn["strict"] = *t.Strict
			}
			tools = append(tools, map[string]any{
				"type":     "function",
				"function": fn,
			})
		}
		out["tools"] = tools
	}
	if req.ToolChoice != nil {
		switch req.ToolChoice.Mode {
		case "auto", "none", "required":
			out["tool_choice"] = req.ToolChoice.Mode
		case "tool":
			if req.ToolChoice.Name != "" {
				out["tool_choice"] = map[string]any{
					"type":     "function",
					"function": map[string]any{"name": req.ToolChoice.Name},
				}
			}
		}
	}
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		out["max_tokens"] = *req.MaxTokens
	}
	if len(req.Stop) > 0 {
		out["stop"] = req.Stop
	}
	if req.Stream {
		out["stream"] = true
		out["stream_options"] = map[string]any{"include_usage": true}
	}
	return out
}

func encodeAnthropicRequest(req *CanonicalRequest) map[string]any {
	maxTok := 4096
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		maxTok = *req.MaxTokens
	} else if req.ThinkingBudget != nil && *req.ThinkingBudget >= maxTok {
		maxTok = *req.ThinkingBudget + 1024
	}
	out := map[string]any{
		"model":      req.Model,
		"max_tokens": maxTok,
	}
	if len(req.System) > 0 {
		out["system"] = strings.Join(req.System, "\n\n")
	}

	// Build strictly alternating user/assistant messages, merging consecutive same-role turns.
	type anthMsg struct {
		role   string
		blocks []any
	}
	var merged []anthMsg
	appendMsgBlocks := func(role string, blocks []any) {
		if len(blocks) == 0 {
			return
		}
		if n := len(merged); n > 0 && merged[n-1].role == role {
			merged[n-1].blocks = append(merged[n-1].blocks, blocks...)
			return
		}
		merged = append(merged, anthMsg{role: role, blocks: blocks})
	}

	for _, msg := range req.Messages {
		role := "user"
		if msg.Role == "assistant" {
			role = "assistant"
		}
		var blocks []any
		for _, pt := range msg.Parts {
			switch pt.Kind {
			case PartThinking:
				if role == "assistant" && pt.Thinking != "" && strings.TrimSpace(pt.Signature) != "" {
					blocks = append(blocks, map[string]any{
						"type":      "thinking",
						"thinking":  pt.Thinking,
						"signature": strings.TrimSpace(pt.Signature),
					})
				}
			case PartText:
				if pt.Text != "" {
					blocks = append(blocks, map[string]any{
						"type": "text",
						"text": pt.Text,
					})
				}
			case PartImage:
				if pt.Image != nil {
					if pt.Image.Base64 != "" {
						mt := pt.Image.MediaType
						if mt == "" {
							mt = "image/png"
						}
						blocks = append(blocks, map[string]any{
							"type": "image",
							"source": map[string]any{
								"type":       "base64",
								"media_type": mt,
								"data":       pt.Image.Base64,
							},
						})
					} else if pt.Image.URL != "" {
						blocks = append(blocks, map[string]any{
							"type": "image",
							"source": map[string]any{
								"type": "url",
								"url":  pt.Image.URL,
							},
						})
					}
				}
			case PartToolCall:
				if pt.ToolCall != nil {
					blocks = append(blocks, map[string]any{
						"type":  "tool_use",
						"id":    sanitizeToolCallID(pt.ToolCall.ID),
						"name":  pt.ToolCall.Name,
						"input": parseJSONObjectOrEmpty(pt.ToolCall.Arguments),
					})
				}
			case PartToolResult:
				if pt.ToolResult != nil {
					blk := map[string]any{
						"type":        "tool_result",
						"tool_use_id": sanitizeToolCallID(pt.ToolResult.CallID),
						"content":     pt.ToolResult.Content,
					}
					if pt.ToolResult.IsError {
						blk["is_error"] = true
					}
					blocks = append(blocks, blk)
				}
			}
		}
		appendMsgBlocks(role, blocks)
	}

	msgs := make([]any, 0, len(merged))
	for _, m := range merged {
		msgs = append(msgs, map[string]any{
			"role":    m.role,
			"content": m.blocks,
		})
	}
	out["messages"] = msgs

	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			toolObj := map[string]any{
				"name":         t.Name,
				"input_schema": ensureObjectSchema(t.Parameters),
			}
			if t.Description != "" {
				toolObj["description"] = t.Description
			}
			tools = append(tools, toolObj)
		}
		out["tools"] = tools
	}
	if req.ToolChoice != nil {
		switch req.ToolChoice.Mode {
		case "auto":
			out["tool_choice"] = map[string]any{"type": "auto"}
		case "required":
			out["tool_choice"] = map[string]any{"type": "any"}
		case "none":
			out["tool_choice"] = map[string]any{"type": "none"}
		case "tool":
			if req.ToolChoice.Name != "" {
				out["tool_choice"] = map[string]any{"type": "tool", "name": req.ToolChoice.Name}
			}
		}
	}
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		out["stop_sequences"] = req.Stop
	}
	if req.ThinkingBudget != nil && *req.ThinkingBudget > 0 {
		out["thinking"] = map[string]any{
			"type":          "enabled",
			"budget_tokens": *req.ThinkingBudget,
		}
	}
	if req.Stream {
		out["stream"] = true
	}
	return out
}

func encodeGeminiRequest(req *CanonicalRequest) map[string]any {
	out := make(map[string]any)
	if len(req.System) > 0 {
		out["systemInstruction"] = map[string]any{
			"parts": []any{map[string]any{"text": strings.Join(req.System, "\n\n")}},
		}
	}

	type gemContent struct {
		role  string
		parts []any
	}
	var merged []gemContent
	appendParts := func(role string, parts []any) {
		if len(parts) == 0 {
			return
		}
		if n := len(merged); n > 0 && merged[n-1].role == role {
			merged[n-1].parts = append(merged[n-1].parts, parts...)
			return
		}
		merged = append(merged, gemContent{role: role, parts: parts})
	}

	for _, msg := range req.Messages {
		role := "user"
		if msg.Role == "assistant" {
			role = "model"
		}
		var parts []any
		for _, pt := range msg.Parts {
			switch pt.Kind {
			case PartThinking:
				if pt.Thinking != "" {
					parts = append(parts, map[string]any{
						"thought": true,
						"text":    pt.Thinking,
					})
				}
			case PartText:
				if pt.Text != "" {
					parts = append(parts, map[string]any{"text": pt.Text})
				}
			case PartImage:
				if pt.Image != nil {
					if pt.Image.Base64 != "" {
						mt := pt.Image.MediaType
						if mt == "" {
							mt = "image/png"
						}
						parts = append(parts, map[string]any{
							"inlineData": map[string]any{
								"mimeType": mt,
								"data":     pt.Image.Base64,
							},
						})
					} else if pt.Image.URL != "" {
						mt := pt.Image.MediaType
						if mt == "" {
							mt = "image/png"
						}
						parts = append(parts, map[string]any{
							"fileData": map[string]any{
								"mimeType": mt,
								"fileUri":  pt.Image.URL,
							},
						})
					}
				}
			case PartToolCall:
				if pt.ToolCall != nil {
					parts = append(parts, map[string]any{
						"functionCall": map[string]any{
							"name": pt.ToolCall.Name,
							"args": parseJSONObjectOrEmpty(pt.ToolCall.Arguments),
						},
					})
				}
			case PartToolResult:
				if pt.ToolResult != nil {
					fnName := strings.TrimSpace(pt.ToolResult.Name)
					if fnName == "" {
						fnName = "tool"
					}
					respObj := wrapGeminiFunctionResponse(pt.ToolResult.Content, pt.ToolResult.IsError)
					parts = append(parts, map[string]any{
						"functionResponse": map[string]any{
							"name":     fnName,
							"response": respObj,
						},
					})
				}
			}
		}
		appendParts(role, parts)
	}

	contents := make([]any, 0, len(merged))
	for _, c := range merged {
		contents = append(contents, map[string]any{
			"role":  c.role,
			"parts": c.parts,
		})
	}
	out["contents"] = contents

	if len(req.Tools) > 0 {
		decls := make([]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			d := map[string]any{
				"name": t.Name,
			}
			if t.Description != "" {
				d["description"] = t.Description
			}
			if params := sanitizeSchemaForGemini(t.Parameters); len(params) > 0 {
				d["parameters"] = params
			}
			decls = append(decls, d)
		}
		out["tools"] = []any{map[string]any{"functionDeclarations": decls}}
	}
	if req.ToolChoice != nil {
		fcc := make(map[string]any)
		switch req.ToolChoice.Mode {
		case "auto":
			fcc["mode"] = "AUTO"
		case "none":
			fcc["mode"] = "NONE"
		case "required":
			fcc["mode"] = "ANY"
		case "tool":
			fcc["mode"] = "ANY"
			if req.ToolChoice.Name != "" {
				fcc["allowedFunctionNames"] = []string{req.ToolChoice.Name}
			}
		}
		if len(fcc) > 0 {
			out["toolConfig"] = map[string]any{"functionCallingConfig": fcc}
		}
	}

	genCfg := make(map[string]any)
	if req.Temperature != nil {
		genCfg["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		genCfg["topP"] = *req.TopP
	}
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		genCfg["maxOutputTokens"] = *req.MaxTokens
	}
	if len(req.Stop) > 0 {
		genCfg["stopSequences"] = req.Stop
	}
	if req.ThinkingBudget != nil && *req.ThinkingBudget > 0 {
		genCfg["thinkingConfig"] = map[string]any{
			"thinkingBudget":  *req.ThinkingBudget,
			"includeThoughts": true,
		}
	}
	if len(genCfg) > 0 {
		out["generationConfig"] = genCfg
	}
	return out
}

// ==================== Non-Streaming Response Decoders ====================

func decodeOpenAIResponse(payload map[string]any, modelHint string) (*CanonicalResponse, error) {
	resp := &CanonicalResponse{
		ID:         asString(payload["id"]),
		Model:      firstNonEmptyString(asString(payload["model"]), modelHint),
		StopReason: "end_turn",
	}
	if choices, ok := payload["choices"].([]any); ok && len(choices) > 0 {
		if c0, okC := choices[0].(map[string]any); okC {
			resp.StopReason = normalizeOpenAIStopReason(asString(c0["finish_reason"]))
			if msg, okM := c0["message"].(map[string]any); okM {
				reasoning := asString(msg["reasoning_content"])
				if reasoning == "" {
					reasoning = asString(msg["reasoning"])
				}
				if reasoning != "" {
					resp.Parts = append(resp.Parts, CanonicalPart{Kind: PartThinking, Thinking: reasoning})
				}
				if txt := extractOpenAITextContent(msg["content"]); txt != "" {
					resp.Parts = append(resp.Parts, CanonicalPart{Kind: PartText, Text: txt})
				}
				if tcs, okT := msg["tool_calls"].([]any); okT {
					for i, rawTC := range tcs {
						tcm, okTC := rawTC.(map[string]any)
						if !okTC {
							continue
						}
						id := strings.TrimSpace(asString(tcm["id"]))
						if id == "" {
							id = fmt.Sprintf("call_%d", i+1)
						}
						fn, _ := tcm["function"].(map[string]any)
						name := strings.TrimSpace(asString(fn["name"]))
						args := asString(fn["arguments"])
						if strings.TrimSpace(args) == "" {
							args = "{}"
						}
						resp.Parts = append(resp.Parts, CanonicalPart{
							Kind: PartToolCall,
							ToolCall: &CanonicalToolCall{
								ID:        id,
								Name:      name,
								Arguments: args,
							},
						})
					}
					if len(tcs) > 0 && resp.StopReason == "end_turn" {
						resp.StopReason = "tool_use"
					}
				}
			}
		}
	}
	if uObj, ok := payload["usage"].(map[string]any); ok {
		pt, _ := asInt(uObj["prompt_tokens"])
		ct, _ := asInt(uObj["completion_tokens"])
		tt, _ := asInt(uObj["total_tokens"])
		var cached int
		if det, okD := uObj["prompt_tokens_details"].(map[string]any); okD {
			cached, _ = asInt(det["cached_tokens"])
		}
		resp.Usage = normalizeCanonicalUsage(CanonicalUsage{
			PromptTokens:     pt,
			CompletionTokens: ct,
			TotalTokens:      tt,
			CachedTokens:     cached,
		})
	}
	return resp, nil
}

func decodeAnthropicResponse(payload map[string]any, modelHint string) (*CanonicalResponse, error) {
	resp := &CanonicalResponse{
		ID:         asString(payload["id"]),
		Model:      firstNonEmptyString(asString(payload["model"]), modelHint),
		StopReason: normalizeAnthropicStopReason(asString(payload["stop_reason"])),
	}
	if blocks, ok := payload["content"].([]any); ok {
		callIdx := 0
		for _, rb := range blocks {
			bm, okB := rb.(map[string]any)
			if !okB {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(asString(bm["type"]))) {
			case "thinking":
				thinking := asString(bm["thinking"])
				if thinking == "" {
					thinking = asString(bm["text"])
				}
				if thinking != "" {
					resp.Parts = append(resp.Parts, CanonicalPart{
						Kind:      PartThinking,
						Thinking:  thinking,
						Signature: strings.TrimSpace(asString(bm["signature"])),
					})
				}
			case "text":
				resp.Parts = append(resp.Parts, CanonicalPart{Kind: PartText, Text: asString(bm["text"])})
			case "tool_use":
				callIdx++
				id := strings.TrimSpace(asString(bm["id"]))
				if id == "" {
					id = fmt.Sprintf("call_%d", callIdx)
				}
				resp.Parts = append(resp.Parts, CanonicalPart{
					Kind: PartToolCall,
					ToolCall: &CanonicalToolCall{
						ID:        id,
						Name:      strings.TrimSpace(asString(bm["name"])),
						Arguments: marshalToolArguments(bm["input"]),
					},
				})
			}
		}
	}
	if uObj, ok := payload["usage"].(map[string]any); ok {
		inTok, _ := asInt(uObj["input_tokens"])
		cacheCreate, _ := asInt(uObj["cache_creation_input_tokens"])
		cacheRead, _ := asInt(uObj["cache_read_input_tokens"])
		outTok, _ := asInt(uObj["output_tokens"])
		totalIn := safeAddInt(safeAddInt(max(0, inTok), max(0, cacheCreate)), max(0, cacheRead))
		resp.Usage = normalizeCanonicalUsage(CanonicalUsage{
			PromptTokens:        totalIn,
			CompletionTokens:    max(0, outTok),
			CachedTokens:        max(0, cacheRead),
			CacheCreationTokens: max(0, cacheCreate),
		})
	}
	return resp, nil
}

func decodeGeminiResponse(payload map[string]any, modelHint string) (*CanonicalResponse, error) {
	resp := &CanonicalResponse{
		ID:         asString(payload["responseId"]),
		Model:      firstNonEmptyString(asString(payload["modelVersion"]), modelHint),
		StopReason: "end_turn",
	}
	hasToolCall := false
	if cands, ok := payload["candidates"].([]any); ok && len(cands) > 0 {
		if c0, okC := cands[0].(map[string]any); okC {
			if fr := asString(firstAny(c0, "finishReason", "finish_reason")); fr != "" {
				resp.StopReason = normalizeGeminiStopReason(fr)
			}
			if content, okCt := c0["content"].(map[string]any); okCt {
				if parts, okP := content["parts"].([]any); okP {
					callIdx := 0
					for _, rp := range parts {
						pm, okM := rp.(map[string]any)
						if !okM {
							continue
						}
						if fc := firstMap(pm, "functionCall", "function_call"); fc != nil {
							callIdx++
							hasToolCall = true
							id := strings.TrimSpace(asString(fc["id"]))
							if id == "" {
								id = fmt.Sprintf("call_%d", callIdx)
							}
							resp.Parts = append(resp.Parts, CanonicalPart{
								Kind: PartToolCall,
								ToolCall: &CanonicalToolCall{
									ID:        id,
									Name:      strings.TrimSpace(asString(fc["name"])),
									Arguments: marshalToolArguments(fc["args"]),
								},
							})
							continue
						}
						if asBool(pm["thought"]) {
							if txt := asString(pm["text"]); txt != "" {
								resp.Parts = append(resp.Parts, CanonicalPart{Kind: PartThinking, Thinking: txt})
							}
							continue
						}
						if txt, okT := pm["text"].(string); okT && txt != "" {
							resp.Parts = append(resp.Parts, CanonicalPart{Kind: PartText, Text: txt})
						}
					}
				}
			}
		}
	} else if pf := firstMap(payload, "promptFeedback", "prompt_feedback"); pf != nil {
		if br := strings.TrimSpace(asString(firstAny(pf, "blockReason", "block_reason"))); br != "" {
			resp.StopReason = "content_filter"
		}
	}
	if hasToolCall && resp.StopReason == "end_turn" {
		resp.StopReason = "tool_use"
	}
	if meta := firstMap(payload, "usageMetadata", "usage_metadata"); meta != nil {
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
		resp.Usage = normalizeCanonicalUsage(CanonicalUsage{
			PromptTokens:     max(0, pt),
			CompletionTokens: max(0, compTok),
			TotalTokens:      max(0, tt),
			CachedTokens:     max(0, cached),
		})
	}
	return resp, nil
}

// ==================== Non-Streaming Response Encoders ====================

func encodeAnthropicResponse(resp *CanonicalResponse) map[string]any {
	id := strings.TrimSpace(resp.ID)
	if id == "" {
		id = fmt.Sprintf("msg_%d", time.Now().UnixNano())
	} else if !strings.HasPrefix(id, "msg_") {
		id = "msg_" + sanitizeToolCallID(id)
	}
	content := make([]any, 0, len(resp.Parts))
	for i, pt := range resp.Parts {
		switch pt.Kind {
		case PartThinking:
			if pt.Thinking != "" {
				content = append(content, map[string]any{
					"type":     "thinking",
					"thinking": pt.Thinking,
				})
			}
		case PartText:
			content = append(content, map[string]any{
				"type": "text",
				"text": pt.Text,
			})
		case PartToolCall:
			if pt.ToolCall != nil {
				callID := pt.ToolCall.ID
				if callID == "" {
					callID = fmt.Sprintf("call_%d", i+1)
				}
				content = append(content, map[string]any{
					"type":  "tool_use",
					"id":    sanitizeToolCallID(callID),
					"name":  pt.ToolCall.Name,
					"input": parseJSONObjectOrEmpty(pt.ToolCall.Arguments),
				})
			}
		}
	}
	return map[string]any{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         resp.Model,
		"content":       content,
		"stop_reason":   toAnthropicStopReason(resp.StopReason),
		"stop_sequence": nil,
		"usage":         encodeAnthropicUsageMap(resp.Usage),
	}
}

func encodeOpenAIResponse(resp *CanonicalResponse) map[string]any {
	id := strings.TrimSpace(resp.ID)
	if id == "" {
		id = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	var (
		thinkingParts []string
		textParts     []string
		toolCalls     []any
	)
	for i, pt := range resp.Parts {
		switch pt.Kind {
		case PartThinking:
			if pt.Thinking != "" {
				thinkingParts = append(thinkingParts, pt.Thinking)
			}
		case PartText:
			textParts = append(textParts, pt.Text)
		case PartToolCall:
			if pt.ToolCall != nil {
				callID := pt.ToolCall.ID
				if callID == "" {
					callID = fmt.Sprintf("call_%d", i+1)
				}
				toolCalls = append(toolCalls, map[string]any{
					"id":   callID,
					"type": "function",
					"function": map[string]any{
						"name":      pt.ToolCall.Name,
						"arguments": ensureJSONObjectString(pt.ToolCall.Arguments),
					},
				})
			}
		}
	}
	msg := map[string]any{"role": "assistant"}
	if len(thinkingParts) > 0 {
		msg["reasoning_content"] = strings.Join(thinkingParts, "\n")
	}
	joinedText := strings.Join(textParts, "")
	if joinedText != "" {
		msg["content"] = joinedText
	} else if len(toolCalls) > 0 {
		msg["content"] = nil
	} else {
		msg["content"] = ""
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	return map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   resp.Model,
		"choices": []any{
			map[string]any{
				"index":         0,
				"message":       msg,
				"finish_reason": toOpenAIStopReason(resp.StopReason),
			},
		},
		"usage": encodeOpenAIUsageMap(resp.Usage),
	}
}

func encodeGeminiResponse(resp *CanonicalResponse) map[string]any {
	parts := make([]any, 0, len(resp.Parts))
	for _, pt := range resp.Parts {
		switch pt.Kind {
		case PartThinking:
			if pt.Thinking != "" {
				parts = append(parts, map[string]any{"thought": true, "text": pt.Thinking})
			}
		case PartText:
			parts = append(parts, map[string]any{"text": pt.Text})
		case PartToolCall:
			if pt.ToolCall != nil {
				fc := map[string]any{
					"name": pt.ToolCall.Name,
					"args": parseJSONObjectOrEmpty(pt.ToolCall.Arguments),
				}
				if pt.ToolCall.ID != "" {
					fc["id"] = pt.ToolCall.ID
				}
				parts = append(parts, map[string]any{"functionCall": fc})
			}
		}
	}
	out := map[string]any{
		"candidates": []any{
			map[string]any{
				"index":        0,
				"finishReason": toGeminiStopReason(resp.StopReason),
				"content": map[string]any{
					"role":  "model",
					"parts": parts,
				},
			},
		},
		"usageMetadata": encodeGeminiUsageMap(resp.Usage),
	}
	if resp.Model != "" {
		out["modelVersion"] = resp.Model
	}
	if resp.ID != "" {
		out["responseId"] = resp.ID
	}
	return out
}

func encodeResponsesResponse(resp *CanonicalResponse) map[string]any {
	id := strings.TrimSpace(resp.ID)
	if id == "" {
		id = fmt.Sprintf("resp_%d", time.Now().UnixNano())
	} else if !strings.HasPrefix(id, "resp_") {
		id = "resp_" + sanitizeToolCallID(id)
	}
	var (
		outputItems   []any
		thinkingParts []string
		textParts     []string
		toolCalls     []*CanonicalToolCall
	)
	for _, pt := range resp.Parts {
		switch pt.Kind {
		case PartThinking:
			if pt.Thinking != "" {
				thinkingParts = append(thinkingParts, pt.Thinking)
			}
		case PartText:
			textParts = append(textParts, pt.Text)
		case PartToolCall:
			if pt.ToolCall != nil {
				toolCalls = append(toolCalls, pt.ToolCall)
			}
		}
	}
	if len(thinkingParts) > 0 {
		outputItems = append(outputItems, map[string]any{
			"id":   "rs_1",
			"type": "reasoning",
			"summary": []any{
				map[string]any{
					"type": "summary_text",
					"text": strings.Join(thinkingParts, "\n"),
				},
			},
		})
	}
	if joined := strings.Join(textParts, ""); joined != "" || len(toolCalls) == 0 {
		outputItems = append(outputItems, map[string]any{
			"id":     "msg_1",
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []any{
				map[string]any{
					"type":        "output_text",
					"text":        joined,
					"annotations": []any{},
				},
			},
		})
	}
	for i, tc := range toolCalls {
		callID := tc.ID
		if callID == "" {
			callID = fmt.Sprintf("call_%d", i+1)
		}
		outputItems = append(outputItems, map[string]any{
			"id":        fmt.Sprintf("fc_%d", i+1),
			"type":      "function_call",
			"status":    "completed",
			"call_id":   callID,
			"name":      tc.Name,
			"arguments": ensureJSONObjectString(tc.Arguments),
		})
	}
	return map[string]any{
		"id":         id,
		"object":     "response",
		"created_at": time.Now().Unix(),
		"status":     "completed",
		"model":      resp.Model,
		"output":     outputItems,
		"usage":      encodeResponsesUsageMap(resp.Usage),
	}
}

// ==================== Usage & Stop-Reason Helpers ====================

func normalizeCanonicalUsage(u CanonicalUsage) CanonicalUsage {
	if u.PromptTokens < 0 {
		u.PromptTokens = 0
	}
	if u.CompletionTokens < 0 {
		u.CompletionTokens = 0
	}
	if u.CachedTokens < 0 {
		u.CachedTokens = 0
	}
	if u.CacheCreationTokens < 0 {
		u.CacheCreationTokens = 0
	}
	if u.TotalTokens <= 0 && (u.PromptTokens > 0 || u.CompletionTokens > 0) {
		u.TotalTokens = safeAddInt(u.PromptTokens, u.CompletionTokens)
	}
	return u
}

func encodeAnthropicUsageMap(u CanonicalUsage) map[string]any {
	u = normalizeCanonicalUsage(u)
	nonCached := u.PromptTokens - u.CachedTokens - u.CacheCreationTokens
	if nonCached < 0 {
		nonCached = 0
	}
	m := map[string]any{
		"input_tokens":  nonCached,
		"output_tokens": u.CompletionTokens,
	}
	if u.CachedTokens > 0 {
		m["cache_read_input_tokens"] = u.CachedTokens
	}
	if u.CacheCreationTokens > 0 {
		m["cache_creation_input_tokens"] = u.CacheCreationTokens
	}
	return m
}

func encodeOpenAIUsageMap(u CanonicalUsage) map[string]any {
	u = normalizeCanonicalUsage(u)
	m := map[string]any{
		"prompt_tokens":     u.PromptTokens,
		"completion_tokens": u.CompletionTokens,
		"total_tokens":      u.TotalTokens,
	}
	if u.CachedTokens > 0 {
		m["prompt_tokens_details"] = map[string]any{
			"cached_tokens": u.CachedTokens,
		}
	}
	return m
}

func encodeGeminiUsageMap(u CanonicalUsage) map[string]any {
	u = normalizeCanonicalUsage(u)
	m := map[string]any{
		"promptTokenCount":     u.PromptTokens,
		"candidatesTokenCount": u.CompletionTokens,
		"totalTokenCount":      u.TotalTokens,
	}
	if u.CachedTokens > 0 {
		m["cachedContentTokenCount"] = u.CachedTokens
	}
	return m
}

func encodeResponsesUsageMap(u CanonicalUsage) map[string]any {
	u = normalizeCanonicalUsage(u)
	m := map[string]any{
		"input_tokens":  u.PromptTokens,
		"output_tokens": u.CompletionTokens,
		"total_tokens":  u.TotalTokens,
		"input_tokens_details": map[string]any{
			"cached_tokens": u.CachedTokens,
		},
	}
	return m
}

func normalizeOpenAIStopReason(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tool_calls", "function_call":
		return "tool_use"
	case "length":
		return "max_tokens"
	case "content_filter":
		return "content_filter"
	default:
		return "end_turn"
	}
}

func normalizeAnthropicStopReason(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tool_use":
		return "tool_use"
	case "max_tokens":
		return "max_tokens"
	case "stop_sequence":
		return "stop_sequence"
	case "refusal":
		return "content_filter"
	default:
		return "end_turn"
	}
}

func normalizeGeminiStopReason(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "MAX_TOKENS":
		return "max_tokens"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return "content_filter"
	default:
		return "end_turn"
	}
}

func toAnthropicStopReason(canonical string) string {
	switch canonical {
	case "tool_use":
		return "tool_use"
	case "max_tokens":
		return "max_tokens"
	case "stop_sequence":
		return "stop_sequence"
	case "content_filter":
		return "refusal"
	default:
		return "end_turn"
	}
}

func toOpenAIStopReason(canonical string) string {
	switch canonical {
	case "tool_use":
		return "tool_calls"
	case "max_tokens":
		return "length"
	case "content_filter":
		return "content_filter"
	default:
		return "stop"
	}
}

func toGeminiStopReason(canonical string) string {
	switch canonical {
	case "max_tokens":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	default:
		return "STOP"
	}
}

// ==================== JSON & Schema Utilities ====================

func decodeJSONObjectWithNumbers(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, fmt.Errorf("expected JSON object")
	}
	return obj, nil
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		if f, err := n.Float64(); err == nil {
			return int(f), true
		}
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	}
	return 0, false
}

func asFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return f, true
		}
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func asStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, okS := item.(string); okS {
			out = append(out, s)
		}
	}
	return out
}

func firstAny(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func firstMap(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		if sub, ok := m[k].(map[string]any); ok {
			return sub
		}
	}
	return nil
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func safeAddInt(a, b int) int {
	if b > 0 && a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}

func marshalToolArguments(raw any) string {
	if raw == nil {
		return "{}"
	}
	if s, ok := raw.(string); ok {
		return ensureJSONObjectString(s)
	}
	b, err := marshalJSONNoEscape(raw)
	if err != nil || len(b) == 0 {
		return "{}"
	}
	return string(b)
}

func ensureJSONObjectString(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	if json.Valid([]byte(trimmed)) {
		return trimmed
	}
	b, err := marshalJSONNoEscape(map[string]any{"raw": trimmed})
	if err != nil {
		return "{}"
	}
	return string(b)
}

func parseJSONObjectOrEmpty(raw string) map[string]any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}
	}
	if obj, err := decodeJSONObjectWithNumbers([]byte(trimmed)); err == nil && obj != nil {
		return obj
	}
	return map[string]any{}
}

func wrapGeminiFunctionResponse(content string, isError bool) map[string]any {
	if isError {
		return map[string]any{"error": content}
	}
	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		if obj, err := decodeJSONObjectWithNumbers([]byte(trimmed)); err == nil && obj != nil {
			return obj
		}
	}
	return map[string]any{"output": content}
}

func sanitizeToolCallID(id string) string {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return "call_1"
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	res := b.String()
	if res == "" {
		return "call_1"
	}
	return res
}

func cloneSchemaValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(val))
		for k, elem := range val {
			cp[k] = cloneSchemaValue(elem)
		}
		return cp
	case []any:
		cp := make([]any, len(val))
		for i, elem := range val {
			cp[i] = cloneSchemaValue(elem)
		}
		return cp
	default:
		return val
	}
}

func cloneSchemaMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	cp, _ := cloneSchemaValue(m).(map[string]any)
	return cp
}

func ensureObjectSchema(m map[string]any) map[string]any {
	if len(m) == 0 {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	cp := cloneSchemaMap(m)
	if _, ok := cp["type"]; !ok {
		cp["type"] = "object"
	}
	return cp
}

// normalizeGeminiSchemaToStandard converts Gemini's uppercase Schema type tokens
// ("OBJECT", "STRING", "INTEGER", etc.) to standard lowercase JSON Schema types.
func normalizeGeminiSchemaToStandard(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k == "type" {
			if s, ok := v.(string); ok {
				out[k] = strings.ToLower(strings.TrimSpace(s))
				continue
			}
		}
		out[k] = normalizeGeminiSchemaValue(v)
	}
	return out
}

func normalizeGeminiSchemaValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return normalizeGeminiSchemaToStandard(val)
	case []any:
		arr := make([]any, len(val))
		for i, elem := range val {
			arr[i] = normalizeGeminiSchemaValue(elem)
		}
		return arr
	default:
		return val
	}
}

// sanitizeSchemaForGemini strips JSON Schema meta-keywords rejected by Gemini's
// FunctionDeclaration.parameters validator while preserving full parameter semantics.
func sanitizeSchemaForGemini(m map[string]any) map[string]any {
	if len(m) == 0 {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch k {
		case "$schema", "$id", "$defs", "definitions", "$comment", "additionalProperties":
			continue
		case "properties":
			if props, ok := v.(map[string]any); ok {
				cleanProps := make(map[string]any, len(props))
				for pk, pv := range props {
					if pm, okM := pv.(map[string]any); okM {
						cleanProps[pk] = sanitizeSchemaForGemini(pm)
					} else {
						cleanProps[pk] = cloneSchemaValue(pv)
					}
				}
				out[k] = cleanProps
				continue
			}
		case "items":
			if itemMap, ok := v.(map[string]any); ok {
				out[k] = sanitizeSchemaForGemini(itemMap)
				continue
			}
		case "type":
			if arr, ok := v.([]any); ok && len(arr) > 0 {
				// Gemini schema expects scalar type + optional nullable: true instead of ["string", "null"].
				var nonNull string
				hasNull := false
				for _, elem := range arr {
					s := strings.ToLower(strings.TrimSpace(asString(elem)))
					if s == "null" {
						hasNull = true
					} else if nonNull == "" && s != "" {
						nonNull = s
					}
				}
				if nonNull != "" {
					out["type"] = nonNull
				}
				if hasNull {
					out["nullable"] = true
				}
				continue
			}
		}
		out[k] = cloneSchemaValue(v)
	}
	return out
}

// ExtractErrorMessage extracts a clean human-readable error message from a non-2xx
// upstream error response body in any supported protocol (OpenAI, Anthropic, Gemini).
func ExtractErrorMessage(proto Kind, body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '[' {
		var arr []map[string]any
		if json.Unmarshal(trimmed, &arr) == nil && len(arr) > 0 {
			if b, err := marshalJSONNoEscape(arr[0]); err == nil {
				trimmed = b
			}
		}
	}
	obj, err := decodeJSONObjectWithNumbers(trimmed)
	if err != nil {
		s := string(trimmed)
		if len(s) > 300 {
			s = s[:300] + "..."
		}
		return s
	}
	if errObj, ok := obj["error"].(map[string]any); ok {
		if msg := strings.TrimSpace(asString(errObj["message"])); msg != "" {
			return msg
		}
	}
	if errStr := strings.TrimSpace(asString(obj["error"])); errStr != "" {
		return errStr
	}
	if msg := strings.TrimSpace(asString(obj["message"])); msg != "" {
		return msg
	}
	if detail := strings.TrimSpace(asString(obj["detail"])); detail != "" {
		return detail
	}
	// Gemini occasionally wraps error objects inside a 1-element array; already handled if object.
	return strconv.QuoteToASCII(string(trimmed[:min(len(trimmed), 240)]))
}
