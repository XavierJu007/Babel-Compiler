package main

import (
	"encoding/json"
	"fmt"
	"net/http"
)

func isResponsesJSONFormat(payload map[string]any) bool {
	textCfg, ok := payload["text"].(map[string]any)
	if !ok {
		return false
	}
	formatCfg, ok := textCfg["format"].(map[string]any)
	if !ok {
		return false
	}
	formatType, _ := formatCfg["type"].(string)
	return formatType == "json_object"
}

var openAIResponsesProxyAdapter = proxyProtocolAdapter{
	protocol:           "openai",
	missingAuthMessage: "代理请求必须携带最终服务的 Authorization 或 api-key；不会使用已保存的编译密钥",
	hasCallerAuth: func(r *http.Request) bool {
		return hasEffectiveRequestHeader(r.Header, "Authorization") || hasEffectiveRequestHeader(r.Header, "api-key")
	},
	resolveTargetURL: func(r *http.Request, p Profile) (string, error) {
		upstreamBase := resolveUpstreamBase(r, "openai", p)
		if upstreamBase == "" {
			upstreamBase = inferOpenAIBaseFromCompilerURL(p.BaseURL)
		}
		if upstreamBase == "" {
			return "", fmt.Errorf("%s", missingOpenAIUpstreamMessage(p.Name))
		}
		targetURL := mergeRequestQuery(buildOpenAIResponsesURL(upstreamBase), stripAuthRawQuery(r.URL.RawQuery))
		if err := validateOutboundURL(targetURL); err != nil {
			return "", fmt.Errorf("上游地址无效: %v", err)
		}
		return targetURL, nil
	},
	collectBlocks: func(payload map[string]any, opts proxyCollectOptions, blocks *[]proxyTextBlock, estOrig, estComp *int) {
		var reqKeywords []string
		if isResponsesJSONFormat(payload) {
			reqKeywords = append(reqKeywords, "json")
		}
		cacheKeyProtected := opts.skipCacheControl && hasOpenAIPromptCacheKey(payload)
		protected := false
		lastCachedInputIdx := -1
		if inputArr, ok := payload["input"].([]any); ok && opts.skipCacheControl {
			for i, item := range inputArr {
				if opts.ctx != nil && opts.ctx.Err() != nil {
					return
				}
				if itemMap, ok := item.(map[string]any); ok && messageHasCacheControl(itemMap) {
					lastCachedInputIdx = i
				}
			}
			if lastCachedInputIdx >= 0 {
				protected = true
			}
		}
		if instr, ok := payload["instructions"].(string); ok {
			if cacheKeyProtected || lastCachedInputIdx >= 0 {
				protected = true
				t := countProxyTokens(instr, opts.tokenEncoding)
				*estOrig += t
				*estComp += t
			} else {
				target := payload
				appendProxyTextBlockWithEncoding(blocks, "system", instr, opts.tokenEncoding, reqKeywords, func(v string) { target["instructions"] = v }, estOrig, estComp)
			}
		}
		switch inputVal := payload["input"].(type) {
		case string:
			target := payload
			appendProxyTextBlockWithEncoding(blocks, "user", inputVal, opts.tokenEncoding, reqKeywords, func(v string) { target["input"] = v }, estOrig, estComp)
		case []any:
			responsesTurns := responsesLogicalTurns(inputVal)
			protectedToolTurns := protectedIndicesFromLogicalTurns(responsesTurns, opts.keepRecentTurns())
			toolTurnNums := toolTurnNumbersFromLogicalTurns(responsesTurns)
			toolTracker := newProxyToolResultTrackerWithMode(opts.compressToolResults && !cacheKeyProtected, opts.toolResultDistill)
			callNames := make(map[string]string)
			slotGroup := 0
			var distillableToolEpochs map[int]int
			if !cacheKeyProtected {
				distillableToolEpochs = distillableEpochsFromLogicalTurns(responsesTurns, protectedToolTurns, lastCachedInputIdx, opts.toolResultDistill)
			}
			for i, item := range inputVal {
				if opts.ctx != nil && opts.ctx.Err() != nil {
					return
				}
				itemMap, ok := item.(map[string]any)
				if !ok {
					continue
				}
				itemType, _ := itemMap["type"].(string)
				if itemType == "function_call" {
					if cid, ok := itemMap["call_id"].(string); ok && cid != "" {
						if name, ok := itemMap["name"].(string); ok && name != "" {
							callNames[cid] = name
						}
					}
					continue
				}
				if itemType == "function_call_output" {
					slotGroup++
					callID, _ := itemMap["call_id"].(string)
					toolName := callNames[callID]
					turnNum := toolTurnNums[i]
					if opts.compressToolResults && !cacheKeyProtected && i > lastCachedInputIdx && !protectedToolTurns[i] {
						epoch := distillableToolEpochs[i]
						distillMode := ""
						if epoch > 0 {
							distillMode = opts.toolResultDistill
						}
						skipLocal := opts.toolResultDistill == "epoch" && epoch == 0
						switch outVal := itemMap["output"].(type) {
						case string:
							target := itemMap
							appendProxyToolResultBlockWithEpoch(blocks, toolTracker, outVal, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, func(v string) { target["output"] = v }, estOrig, estComp)
						case []any:
							for _, sub := range outVal {
								if subMap, ok := sub.(map[string]any); ok {
									subType, _ := subMap["type"].(string)
									if subType == "input_text" || subType == "text" {
										if opts.skipCacheControl && hasCacheControl(subMap) {
											t, _ := subMap["text"].(string)
											tok := countProxyTokens(t, opts.tokenEncoding)
											*estOrig += tok
											*estComp += tok
											toolTracker.record(t, turnNum, slotGroup, callID, toolName, "", -1)
											continue
										}
										if txt, ok := subMap["text"].(string); ok {
											target := subMap
											appendProxyToolResultBlockWithEpoch(blocks, toolTracker, txt, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, func(v string) { target["text"] = v }, estOrig, estComp)
										}
									}
								}
							}
						}
					} else {
						accumulateRawContentTokensWithEncoding(itemMap["output"], opts.tokenEncoding, estOrig, estComp)
						recordProtectedToolContentToTracker(toolTracker, itemMap["output"], turnNum, slotGroup, callID, toolName)
					}
					continue
				}
				// Only compress message items; skip function_call / reasoning items.
				if itemType != "" && itemType != "message" {
					continue
				}
				role, _ := itemMap["role"].(string)
				eligible := role == "system" || role == "user" || (opts.compressDeveloper && role == "developer")
				if !eligible {
					if contentStr, ok := itemMap["content"].(string); ok {
						t := countProxyTokens(contentStr, opts.tokenEncoding)
						*estOrig += t
						*estComp += t
					}
					continue
				}
				if cacheKeyProtected && (role == "system" || role == "developer") {
					protected = true
					accumulateRawContentTokensWithEncoding(itemMap["content"], opts.tokenEncoding, estOrig, estComp)
					continue
				}
				switch content := itemMap["content"].(type) {
				case string:
					if i <= lastCachedInputIdx {
						t := countProxyTokens(content, opts.tokenEncoding)
						*estOrig += t
						*estComp += t
						continue
					}
					target := itemMap
					appendProxyTextBlockWithEncoding(blocks, role, content, opts.tokenEncoding, reqKeywords, func(v string) { target["content"] = v }, estOrig, estComp)
				case []any:
					msgLevelCached := opts.skipCacheControl && hasCacheControl(itemMap)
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
						partMap, ok := part.(map[string]any)
						if !ok {
							continue
						}
						partType, _ := partMap["type"].(string)
						if partType == "input_text" || partType == "text" {
							if txt, ok := partMap["text"].(string); ok {
								if i < lastCachedInputIdx || msgLevelCached || j <= lastCachedPartIdx {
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
			toolTracker.resolveDuplicates(blocks, opts.tokenEncoding)
		}
		if tools, ok := payload["tools"].([]any); ok {
			if cacheKeyProtected || lastCachedInputIdx >= 0 {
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
				InputTokens        int `json:"input_tokens"`
				InputTokensDetails struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(respBytes, &nonStreamResp) == nil && nonStreamResp.Usage.InputTokens > 0 {
			return proxyUpstreamUsage{
				PromptTokens: nonStreamResp.Usage.InputTokens,
				CachedTokens: nonStreamResp.Usage.InputTokensDetails.CachedTokens,
			}
		}
		return proxyUpstreamUsage{}
	},
	newSSESampler: newOpenAIResponsesSSEUsageSampler,
}

func openAIResponsesProxyHandler(w http.ResponseWriter, r *http.Request) {
	handleStructuredProxy(w, r, openAIResponsesProxyAdapter)
}
