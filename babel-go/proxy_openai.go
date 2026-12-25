package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
)

func isJSONResponseFormat(payload map[string]any) bool {
	rf, ok := payload["response_format"].(map[string]any)
	if !ok {
		return false
	}
	rfType, _ := rf["type"].(string)
	return rfType == "json_object"
}

func hasOpenAIPromptCacheKey(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	for _, field := range []string{"prompt_cache_key", "prompt_cache_retention"} {
		if s, ok := payload[field].(string); ok && strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func accumulateRawContentTokens(content any, estOrig, estComp *int) {
	accumulateRawContentTokensWithContext(context.Background(), content, "", estOrig, estComp)
}

func accumulateRawContentTokensWithEncoding(content any, encoding string, estOrig, estComp *int) {
	accumulateRawContentTokensWithContext(context.Background(), content, encoding, estOrig, estComp)
}

func accumulateRawJSONValueTokensWithContext(ctx context.Context, val any, encoding string, estOrig, estComp *int) {
	if val == nil {
		return
	}
	switch v := val.(type) {
	case string:
		if v == "" {
			return
		}
		t := countProxyTokensContext(ctx, v, encoding)
		*estOrig += t
		*estComp += t
	case json.RawMessage:
		if len(v) == 0 {
			return
		}
		trimmed := bytes.TrimSpace(v)
		if len(trimmed) == 0 || bytes.Equal(trimmed, jsonNullBytes) {
			return
		}
		if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
			if decoded, ok := decodeJSONStringToken(trimmed); ok {
				if decoded == "" {
					return
				}
				t := countProxyTokensContext(ctx, decoded, encoding)
				*estOrig += t
				*estComp += t
				return
			}
		}
		t := countProxyTokensBytesNoRetain(trimmed, encoding)
		*estOrig += t
		*estComp += t
	case bool, float64, float32, int, int64, json.Number:
		t := countProxyTokensContext(ctx, fmt.Sprint(v), encoding)
		*estOrig += t
		*estComp += t
	default:
		buf, encoded, err := marshalProxyValueToPooledBuf(v)
		if err != nil {
			return
		}
		if len(encoded) > 0 {
			t := countProxyTokensBytesNoRetain(encoded, encoding)
			*estOrig += t
			*estComp += t
		}
		releaseProxyMarshalBuf(buf)
	}
}

const maxRawContentTokenDepth = 8

func accumulateStringTokenField(ctx context.Context, m map[string]any, key, encoding string, estOrig, estComp *int) {
	if s, ok := m[key].(string); ok && s != "" {
		t := countProxyTokensContext(ctx, s, encoding)
		*estOrig += t
		*estComp += t
	}
}

func accumulateWebSearchItemTokensWithContext(ctx context.Context, item map[string]any, encoding string, estOrig, estComp *int) {
	if item == nil {
		return
	}
	for _, field := range []string{"title", "url", "page_age", "snippet", "text", "error_code", "message"} {
		accumulateStringTokenField(ctx, item, field, encoding, estOrig, estComp)
	}
}

func accumulateDocumentSourceTokensWithContext(ctx context.Context, src any, encoding string, estOrig, estComp *int, depth int) {
	if src == nil || depth > maxRawContentTokenDepth {
		return
	}
	switch s := src.(type) {
	case map[string]any:
		srcType, _ := s["type"].(string)
		switch srcType {
		case "text":
			accumulateStringTokenField(ctx, s, "data", encoding, estOrig, estComp)
		case "content":
			accumulateRawContentTokensWithDepth(ctx, s["content"], encoding, estOrig, estComp, depth+1)
		case "url":
			accumulateStringTokenField(ctx, s, "url", encoding, estOrig, estComp)
		case "base64":
			return
		}
	case json.RawMessage:
		trimmed := bytes.TrimSpace(s)
		if len(trimmed) < 2 || trimmed[0] != '{' {
			return
		}
		sc := passthroughScanner{raw: trimmed, pos: 0}
		var typeS, typeE, dataS, dataE, urlS, urlE, contentS, contentE int
		hasType, hasData, hasURL, hasContent := false, false, false, false
		ok := sc.walkObject(func(k []byte) bool {
			switch {
			case jsonKeyEquals(k, "type"):
				if sc.pos < len(trimmed) && trimmed[sc.pos] == '"' {
					var okS bool
					typeS, typeE, okS = sc.scanString()
					hasType = okS
					return okS
				}
				return sc.skipValue()
			case jsonKeyEquals(k, "data"):
				if sc.pos < len(trimmed) && trimmed[sc.pos] == '"' {
					var okS bool
					dataS, dataE, okS = sc.scanString()
					hasData = okS
					return okS
				}
				return sc.skipValue()
			case jsonKeyEquals(k, "url"):
				if sc.pos < len(trimmed) && trimmed[sc.pos] == '"' {
					var okS bool
					urlS, urlE, okS = sc.scanString()
					hasURL = okS
					return okS
				}
				return sc.skipValue()
			case jsonKeyEquals(k, "content"):
				vs := sc.pos
				if !sc.skipValue() {
					return false
				}
				contentS, contentE, hasContent = vs, sc.pos, true
				return true
			default:
				return sc.skipValue()
			}
		})
		if !ok || !hasType {
			return
		}
		switch {
		case jsonKeyEquals(trimmed[typeS:typeE], "text"):
			if hasData && dataE > dataS {
				if decoded, okDec := decodeJSONStringToken(trimmed[dataS:dataE]); okDec && decoded != "" {
					t := countProxyTokensContext(ctx, decoded, encoding)
					*estOrig += t
					*estComp += t
				}
			}
		case jsonKeyEquals(trimmed[typeS:typeE], "url"):
			if hasURL && urlE > urlS {
				if decoded, okDec := decodeJSONStringToken(trimmed[urlS:urlE]); okDec && decoded != "" {
					t := countProxyTokensContext(ctx, decoded, encoding)
					*estOrig += t
					*estComp += t
				}
			}
		case jsonKeyEquals(trimmed[typeS:typeE], "content"):
			if hasContent && contentE > contentS {
				if decoded, err := decodeProxyJSONValue(trimmed[contentS:contentE]); err == nil {
					accumulateRawContentTokensWithDepth(ctx, decoded, encoding, estOrig, estComp, depth+1)
				}
			}
		case jsonKeyEquals(trimmed[typeS:typeE], "base64"):
			return
		}
	}
}

func accumulateContentBlockTokensWithContext(ctx context.Context, partMap map[string]any, encoding string, estOrig, estComp *int, depth int) {
	if partMap == nil || depth > maxRawContentTokenDepth {
		return
	}
	pt, _ := partMap["type"].(string)
	switch pt {
	case "text", "input_text", "output_text":
		accumulateStringTokenField(ctx, partMap, "text", encoding, estOrig, estComp)
	case "thinking":
		// Keep thinking.signature strictly untouched and uncounted.
		accumulateStringTokenField(ctx, partMap, "thinking", encoding, estOrig, estComp)
	case "redacted_thinking":
		// Keep redacted_thinking.data opaque and strictly unmutated.
		return
	case "refusal":
		accumulateStringTokenField(ctx, partMap, "refusal", encoding, estOrig, estComp)
	case "tool_use", "server_tool_use":
		accumulateStringTokenField(ctx, partMap, "name", encoding, estOrig, estComp)
		accumulateRawJSONValueTokensWithContext(ctx, partMap["input"], encoding, estOrig, estComp)
	case "mcp_tool_use":
		accumulateStringTokenField(ctx, partMap, "server_name", encoding, estOrig, estComp)
		accumulateStringTokenField(ctx, partMap, "name", encoding, estOrig, estComp)
		accumulateRawJSONValueTokensWithContext(ctx, partMap["input"], encoding, estOrig, estComp)
	case "tool_result", "mcp_tool_result":
		switch tc := partMap["content"].(type) {
		case string, []any:
			accumulateRawContentTokensWithDepth(ctx, tc, encoding, estOrig, estComp, depth+1)
		default:
			accumulateRawJSONValueTokensWithContext(ctx, tc, encoding, estOrig, estComp)
		}
	case "web_search_tool_result":
		switch c := partMap["content"].(type) {
		case string:
			t := countProxyTokensContext(ctx, c, encoding)
			*estOrig += t
			*estComp += t
		case []any:
			for _, elem := range c {
				if m, ok := elem.(map[string]any); ok {
					accumulateWebSearchItemTokensWithContext(ctx, m, encoding, estOrig, estComp)
				}
			}
		case map[string]any:
			accumulateWebSearchItemTokensWithContext(ctx, c, encoding, estOrig, estComp)
		}
	case "web_search_result", "web_search_tool_result_error":
		accumulateWebSearchItemTokensWithContext(ctx, partMap, encoding, estOrig, estComp)
	case "search_result":
		accumulateStringTokenField(ctx, partMap, "title", encoding, estOrig, estComp)
		accumulateStringTokenField(ctx, partMap, "source", encoding, estOrig, estComp)
		accumulateRawContentTokensWithDepth(ctx, partMap["content"], encoding, estOrig, estComp, depth+1)
	case "document":
		accumulateStringTokenField(ctx, partMap, "title", encoding, estOrig, estComp)
		accumulateStringTokenField(ctx, partMap, "context", encoding, estOrig, estComp)
		accumulateDocumentSourceTokensWithContext(ctx, partMap["source"], encoding, estOrig, estComp, depth)
	}
}

func accumulateRawContentTokensWithContext(ctx context.Context, content any, encoding string, estOrig, estComp *int) {
	accumulateRawContentTokensWithDepth(ctx, content, encoding, estOrig, estComp, 0)
}

func accumulateRawContentTokensWithDepth(ctx context.Context, content any, encoding string, estOrig, estComp *int, depth int) {
	if content == nil || depth > maxRawContentTokenDepth {
		return
	}
	switch c := content.(type) {
	case string:
		t := countProxyTokensContext(ctx, c, encoding)
		*estOrig += t
		*estComp += t
	case []any:
		for _, part := range c {
			if ctx != nil && ctx.Err() != nil {
				return
			}
			if partMap, ok := part.(map[string]any); ok {
				accumulateContentBlockTokensWithContext(ctx, partMap, encoding, estOrig, estComp, depth)
			}
		}
	}
}

var openAIProxyAdapter = proxyProtocolAdapter{
	protocol:           "openai",
	missingAuthMessage: "代理请求必须携带最终服务的 Authorization 或 api-key；不会使用已保存的编译密钥",
	hasCallerAuth: func(r *http.Request) bool {
		return hasEffectiveRequestHeader(r.Header, "Authorization") || hasEffectiveRequestHeader(r.Header, "api-key")
	},
	resolveTargetURL: func(r *http.Request, p Profile) (string, error) {
		upstreamBase := resolveUpstreamBase(r, "openai", p)
		if upstreamBase == "" {
			return "", fmt.Errorf("%s", missingOpenAIUpstreamMessage(p.Name))
		}
		targetURL := mergeRequestQuery(buildOpenAICompletionsURL(upstreamBase), stripAuthRawQuery(r.URL.RawQuery))
		if err := validateOutboundURL(targetURL); err != nil {
			return "", fmt.Errorf("上游地址无效: %v", err)
		}
		return targetURL, nil
	},
	collectBlocks: func(payload map[string]any, opts proxyCollectOptions, blocks *[]proxyTextBlock, estOrig, estComp *int) {
		var reqKeywords []string
		if isJSONResponseFormat(payload) {
			reqKeywords = append(reqKeywords, "json")
		}
		cacheKeyProtected := opts.skipCacheControl && hasOpenAIPromptCacheKey(payload)
		protected := false
		lastCachedMsgIdx := -1
		if msgs, ok := payload["messages"].([]any); ok {
			if opts.skipCacheControl {
				for i, m := range msgs {
					if msgMap, ok := m.(map[string]any); ok && messageHasCacheControl(msgMap) {
						lastCachedMsgIdx = i
					}
				}
				if lastCachedMsgIdx >= 0 {
					protected = true
				}
			}
			openAITurns := openAIChatLogicalTurns(msgs)
			protectedToolTurns := protectedIndicesFromLogicalTurns(openAITurns, opts.keepRecentTurns())
			toolTurnNums := toolTurnNumbersFromLogicalTurns(openAITurns)
			toolTracker := newProxyToolResultTrackerWithMode(opts.compressToolResults && !cacheKeyProtected, opts.toolResultDistill)
			callNames := make(map[string]string)
			fileTargets := newToolCallFileTargetIndex()
			cmdTargets := newToolCallCommandTargetIndex()
			slotGroup := 0
			var distillableToolEpochs map[int]int
			if !cacheKeyProtected {
				distillableToolEpochs = distillableEpochsFromLogicalTurns(openAITurns, protectedToolTurns, lastCachedMsgIdx, opts.toolResultDistill)
			}
			for i, m := range msgs {
				if opts.ctx != nil && opts.ctx.Err() != nil {
					return
				}
				msgMap, ok := m.(map[string]any)
				if !ok {
					continue
				}
				role, _ := msgMap["role"].(string)
				if role == "assistant" {
					if toolCalls, ok := msgMap["tool_calls"].([]any); ok {
						for _, tc := range toolCalls {
							if tcMap, ok := tc.(map[string]any); ok {
								id, _ := tcMap["id"].(string)
								if fnMap, ok := tcMap["function"].(map[string]any); ok {
									if fnName, _ := fnMap["name"].(string); fnName != "" {
										if id != "" {
											callNames[id] = fnName
										}
										fileTargets.recordCall(id, fnName, fnMap["arguments"])
										cmdTargets.recordCall(id, fnName, fnMap["arguments"])
										accumulateRawJSONValueTokensWithContext(opts.ctx, fnName, opts.tokenEncoding, estOrig, estComp)
									}
									accumulateRawJSONValueTokensWithContext(opts.ctx, fnMap["arguments"], opts.tokenEncoding, estOrig, estComp)
								}
							}
						}
					}
					if legacyCall, ok := msgMap["function_call"].(map[string]any); ok {
						if fnName, _ := legacyCall["name"].(string); fnName != "" {
							fileTargets.recordCall("", fnName, legacyCall["arguments"])
							cmdTargets.recordCall("", fnName, legacyCall["arguments"])
						}
						accumulateRawJSONValueTokensWithContext(opts.ctx, legacyCall["name"], opts.tokenEncoding, estOrig, estComp)
						accumulateRawJSONValueTokensWithContext(opts.ctx, legacyCall["arguments"], opts.tokenEncoding, estOrig, estComp)
					}
				}
				// Compile only system/user by default; developer is opt-in via
				// BABEL_PROXY_COMPRESS_DEVELOPER / X-Babel-Compress-Developer.
				eligible := role == "system" || role == "user" || (opts.compressDeveloper && role == "developer")
				if !eligible {
					if role == "tool" {
						slotGroup++
						callID, _ := msgMap["tool_call_id"].(string)
						toolName := callNames[callID]
						fileTarget := fileTargets.lookup(callID, toolName)
						cmdTarget := cmdTargets.lookup(callID, toolName)
						turnNum := toolTurnNums[i]
						if opts.compressToolResults && !cacheKeyProtected && i > lastCachedMsgIdx && !protectedToolTurns[i] {
							epoch := distillableToolEpochs[i]
							distillMode := ""
							if epoch > 0 {
								distillMode = opts.toolResultDistill
							}
							skipLocal := opts.toolResultDistill == "epoch" && epoch == 0
							switch tc := msgMap["content"].(type) {
							case string:
								target := msgMap
								prevLen := len(*blocks)
								appendProxyToolResultBlockWithEpochAndTargetsContext(opts.ctx, blocks, toolTracker, tc, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget, func(v string) { target["content"] = v }, estOrig, estComp)
								setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("messages"), jsonIdxStep(i), jsonKeyStep("content"))
							case []any:
								for subIdx, part := range tc {
									if partMap, ok := part.(map[string]any); ok && partMap["type"] == "text" {
										if opts.skipCacheControl && hasCacheControl(partMap) {
											t, _ := partMap["text"].(string)
											tok := countProxyTokensContext(opts.ctx, t, opts.tokenEncoding)
											*estOrig += tok
											*estComp += tok
											toolTracker.recordWithTargets(t, turnNum, slotGroup, callID, toolName, "", -1, fileTarget, cmdTarget)
											continue
										}
										if txt, ok := partMap["text"].(string); ok {
											target := partMap
											prevLen := len(*blocks)
											appendProxyToolResultBlockWithEpochAndTargetsContext(opts.ctx, blocks, toolTracker, txt, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget, func(v string) { target["text"] = v }, estOrig, estComp)
											setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("messages"), jsonIdxStep(i), jsonKeyStep("content"), jsonIdxStep(subIdx), jsonKeyStep("text"))
										}
									}
								}
							}
							continue
						}
						accumulateRawContentTokensWithContext(opts.ctx, msgMap["content"], opts.tokenEncoding, estOrig, estComp)
						recordProtectedToolContentToTrackerWithTargets(toolTracker, msgMap["content"], turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget)
						continue
					}
					accumulateRawContentTokensWithContext(opts.ctx, msgMap["content"], opts.tokenEncoding, estOrig, estComp)
					continue
				}
				if cacheKeyProtected && (role == "system" || role == "developer") {
					protected = true
					accumulateRawContentTokensWithContext(opts.ctx, msgMap["content"], opts.tokenEncoding, estOrig, estComp)
					continue
				}
				switch content := msgMap["content"].(type) {
				case string:
					if i <= lastCachedMsgIdx {
						t := countProxyTokensContext(opts.ctx, content, opts.tokenEncoding)
						*estOrig += t
						*estComp += t
						continue
					}
					target := msgMap
					prevLen := len(*blocks)
					appendProxyTextBlockWithContext(opts.ctx, blocks, role, content, opts.tokenEncoding, reqKeywords, func(v string) { target["content"] = v }, estOrig, estComp)
					setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("messages"), jsonIdxStep(i), jsonKeyStep("content"))
				case []any:
					msgLevelCached := opts.skipCacheControl && hasCacheControl(msgMap)
					lastCachedPartIdx := -1
					if opts.skipCacheControl {
						for j, part := range content {
							if partMap, ok := part.(map[string]any); ok && messageHasCacheControl(partMap) {
								lastCachedPartIdx = j
							}
						}
						if msgLevelCached || lastCachedPartIdx >= 0 {
							protected = true
						}
					}
					for j, part := range content {
						if partMap, ok := part.(map[string]any); ok {
							if partMap["type"] == "text" {
								if txt, ok := partMap["text"].(string); ok {
									if i < lastCachedMsgIdx || msgLevelCached || j <= lastCachedPartIdx {
										t := countProxyTokensContext(opts.ctx, txt, opts.tokenEncoding)
										*estOrig += t
										*estComp += t
										continue
									}
									target := partMap
									prevLen := len(*blocks)
									appendProxyTextBlockWithContext(opts.ctx, blocks, role, txt, opts.tokenEncoding, reqKeywords, func(v string) { target["text"] = v }, estOrig, estComp)
									setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("messages"), jsonIdxStep(i), jsonKeyStep("content"), jsonIdxStep(j), jsonKeyStep("text"))
								}
							}
						}
					}
				}
			}
			toolTracker.resolveDuplicatesContext(opts.ctx, blocks, opts.tokenEncoding)
		}
		if tools, ok := payload["tools"].([]any); ok {
			toolOrig, toolComp := estOrig, estComp
			if opts.excludeToolsFromTotals {
				var ignoredOrig, ignoredComp int
				toolOrig, toolComp = &ignoredOrig, &ignoredComp
			}
			if cacheKeyProtected || lastCachedMsgIdx >= 0 {
				protected = true
				estimateToolsDescriptionsTokensWithContext(opts.ctx, tools, opts.tokenEncoding, toolOrig, toolComp)
			} else if collectToolsBlocksWithPolicy(opts.ctx, tools, opts.skipCacheControl, opts.compressToolDescriptions, opts.tokenEncoding, blocks, toolOrig, toolComp) {
				protected = true
			}
		}
		if protected {
			proxyMetrics.cachePrefixProtectedTotal.Add(1)
		}
	},
	prepareHeaders: func(dst, src http.Header) {
		copyProxyRequestHeadersForProtocol(dst, src, "openai")
		dst.Set("Content-Type", "application/json")
	},
	extractUsage: func(respBytes []byte) proxyUpstreamUsage {
		u := protocol.ExtractOpenAIUsage(respBytes)
		return proxyUpstreamUsage{
			PromptTokens:        u.PromptTokens,
			CachedTokens:        u.CachedTokens,
			CacheCreationTokens: u.CacheCreationTokens,
		}
	},
	newSSESampler: newOpenAISSEUsageSampler,
}

func openAIProxyHandler(w http.ResponseWriter, r *http.Request) {
	handleStructuredProxy(w, r, openAIProxyAdapter)
}
