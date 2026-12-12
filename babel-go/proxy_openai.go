package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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
	accumulateRawContentTokensWithEncoding(content, "", estOrig, estComp)
}

func accumulateRawContentTokensWithEncoding(content any, encoding string, estOrig, estComp *int) {
	switch c := content.(type) {
	case string:
		t := countProxyTokens(c, encoding)
		*estOrig += t
		*estComp += t
	case []any:
		for _, part := range c {
			if partMap, ok := part.(map[string]any); ok {
				pt, _ := partMap["type"].(string)
				if pt == "text" || pt == "input_text" {
					if txt, ok := partMap["text"].(string); ok {
						t := countProxyTokens(txt, encoding)
						*estOrig += t
						*estComp += t
					}
				}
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
		targetURL := stripAuthQueryParams(compilerRequestURL(p.BaseURL))
		if upstreamBase != "" {
			targetURL = buildOpenAICompletionsURL(upstreamBase)
		}
		targetURL = mergeRequestQuery(targetURL, stripAuthRawQuery(r.URL.RawQuery))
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
									if fnName, _ := fnMap["name"].(string); id != "" && fnName != "" {
										callNames[id] = fnName
									}
								}
							}
						}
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
								appendProxyToolResultBlockWithEpoch(blocks, toolTracker, tc, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, func(v string) { target["content"] = v }, estOrig, estComp)
							case []any:
								for _, part := range tc {
									if partMap, ok := part.(map[string]any); ok && partMap["type"] == "text" {
										if opts.skipCacheControl && hasCacheControl(partMap) {
											t, _ := partMap["text"].(string)
											tok := countProxyTokens(t, opts.tokenEncoding)
											*estOrig += tok
											*estComp += tok
											toolTracker.record(t, turnNum, slotGroup, callID, toolName, "", -1)
											continue
										}
										if txt, ok := partMap["text"].(string); ok {
											target := partMap
											appendProxyToolResultBlockWithEpoch(blocks, toolTracker, txt, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, func(v string) { target["text"] = v }, estOrig, estComp)
										}
									}
								}
							}
							continue
						}
						accumulateRawContentTokensWithEncoding(msgMap["content"], opts.tokenEncoding, estOrig, estComp)
						recordProtectedToolContentToTracker(toolTracker, msgMap["content"], turnNum, slotGroup, callID, toolName)
						continue
					}
					accumulateRawContentTokensWithEncoding(msgMap["content"], opts.tokenEncoding, estOrig, estComp)
					continue
				}
				if cacheKeyProtected && (role == "system" || role == "developer") {
					protected = true
					accumulateRawContentTokensWithEncoding(msgMap["content"], opts.tokenEncoding, estOrig, estComp)
					continue
				}
				switch content := msgMap["content"].(type) {
				case string:
					if i <= lastCachedMsgIdx {
						t := countProxyTokens(content, opts.tokenEncoding)
						*estOrig += t
						*estComp += t
						continue
					}
					target := msgMap
					appendProxyTextBlockWithEncoding(blocks, role, content, opts.tokenEncoding, reqKeywords, func(v string) { target["content"] = v }, estOrig, estComp)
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
										t := countProxyTokens(txt, opts.tokenEncoding)
										*estOrig += t
										*estComp += t
										continue
									}
									target := partMap
									appendProxyTextBlockWithEncoding(blocks, role, txt, opts.tokenEncoding, reqKeywords, func(v string) { target["text"] = v }, estOrig, estComp)
								}
							}
						}
					}
				}
			}
			toolTracker.resolveDuplicates(blocks, opts.tokenEncoding)
		}
		if tools, ok := payload["tools"].([]any); ok {
			if cacheKeyProtected || lastCachedMsgIdx >= 0 {
				protected = true
				estimateToolsDescriptionsTokensWithContext(opts.ctx, tools, opts.tokenEncoding, estOrig, estComp)
			} else if collectToolsBlocksWithPolicy(opts.ctx, tools, opts.skipCacheControl, opts.compressToolDescriptions, opts.tokenEncoding, blocks, estOrig, estComp) {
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
		var nonStreamResp struct {
			Usage struct {
				PromptTokens        int `json:"prompt_tokens"`
				PromptTokensDetails struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(respBytes, &nonStreamResp) == nil && nonStreamResp.Usage.PromptTokens > 0 {
			return proxyUpstreamUsage{
				PromptTokens: nonStreamResp.Usage.PromptTokens,
				CachedTokens: nonStreamResp.Usage.PromptTokensDetails.CachedTokens,
			}
		}
		return proxyUpstreamUsage{}
	},
	newSSESampler: newOpenAISSEUsageSampler,
}

func openAIProxyHandler(w http.ResponseWriter, r *http.Request) {
	handleStructuredProxy(w, r, openAIProxyAdapter)
}
