package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
)

func isResponsesBase64DataURIString(s string) bool {
	s = strings.TrimLeft(s, " \t\r\n")
	if len(s) < len("data:;base64,") || !strings.EqualFold(s[:5], "data:") {
		return false
	}
	// Media type + parameters precede the first comma; bound scan so multi-MB payloads stay O(1).
	limit := len(s)
	if limit > 256 {
		limit = 256
	}
	comma := strings.IndexByte(s[:limit], ',')
	if comma <= 5 {
		return false
	}
	return strings.Contains(strings.ToLower(s[5:comma]), ";base64")
}

func isResponsesBase64DataURI(val any) bool {
	switch v := val.(type) {
	case string:
		return isResponsesBase64DataURIString(v)
	case map[string]any:
		if u, ok := v["url"].(string); ok {
			return isResponsesBase64DataURIString(u)
		}
	}
	return false
}

func accumulateResponsesOutputTokensWithContext(ctx context.Context, val any, encoding string, estOrig, estComp *int) {
	if val == nil {
		return
	}
	switch v := val.(type) {
	case string:
		if isResponsesBase64DataURIString(v) {
			return
		}
		accumulateRawJSONValueTokensWithContext(ctx, v, encoding, estOrig, estComp)
	case []any:
		accumulateRawContentTokensWithContext(ctx, v, encoding, estOrig, estComp)
	case map[string]any:
		t, _ := v["type"].(string)
		if t == "computer_screenshot" || t == "input_image" || t == "input_file" {
			return
		}
		if isResponsesBase64DataURI(v["image_url"]) || isResponsesBase64DataURI(v["file_data"]) {
			var filtered map[string]any
			for k, fieldVal := range v {
				if (k == "image_url" || k == "file_data") && isResponsesBase64DataURI(fieldVal) {
					continue
				}
				if filtered == nil {
					filtered = make(map[string]any, len(v)-1)
				}
				filtered[k] = fieldVal
			}
			if len(filtered) > 0 {
				accumulateRawJSONValueTokensWithContext(ctx, filtered, encoding, estOrig, estComp)
			}
			return
		}
		accumulateRawJSONValueTokensWithContext(ctx, v, encoding, estOrig, estComp)
	default:
		accumulateRawJSONValueTokensWithContext(ctx, v, encoding, estOrig, estComp)
	}
}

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
				t := countProxyTokensContext(opts.ctx, instr, opts.tokenEncoding)
				*estOrig += t
				*estComp += t
			} else {
				target := payload
				prevLen := len(*blocks)
				appendProxyTextBlockWithContext(opts.ctx, blocks, "system", instr, opts.tokenEncoding, reqKeywords, func(v string) { target["instructions"] = v }, estOrig, estComp)
				setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("instructions"))
			}
		}
		switch inputVal := payload["input"].(type) {
		case string:
			target := payload
			prevLen := len(*blocks)
			appendProxyTextBlockWithContext(opts.ctx, blocks, "user", inputVal, opts.tokenEncoding, reqKeywords, func(v string) { target["input"] = v }, estOrig, estComp)
			setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("input"))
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
					accumulateRawJSONValueTokensWithContext(opts.ctx, itemMap["name"], opts.tokenEncoding, estOrig, estComp)
					accumulateRawJSONValueTokensWithContext(opts.ctx, itemMap["arguments"], opts.tokenEncoding, estOrig, estComp)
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
							prevLen := len(*blocks)
							appendProxyToolResultBlockWithEpochContext(opts.ctx, blocks, toolTracker, outVal, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, func(v string) { target["output"] = v }, estOrig, estComp)
							setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("input"), jsonIdxStep(i), jsonKeyStep("output"))
						case []any:
							for subIdx, sub := range outVal {
								if subMap, ok := sub.(map[string]any); ok {
									subType, _ := subMap["type"].(string)
									if subType == "input_text" || subType == "text" {
										if opts.skipCacheControl && hasCacheControl(subMap) {
											t, _ := subMap["text"].(string)
											tok := countProxyTokensContext(opts.ctx, t, opts.tokenEncoding)
											*estOrig += tok
											*estComp += tok
											toolTracker.record(t, turnNum, slotGroup, callID, toolName, "", -1)
											continue
										}
										if txt, ok := subMap["text"].(string); ok {
											target := subMap
											prevLen := len(*blocks)
											appendProxyToolResultBlockWithEpochContext(opts.ctx, blocks, toolTracker, txt, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, func(v string) { target["text"] = v }, estOrig, estComp)
											setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("input"), jsonIdxStep(i), jsonKeyStep("output"), jsonIdxStep(subIdx), jsonKeyStep("text"))
										}
									}
								}
							}
						}
					} else {
						accumulateRawContentTokensWithContext(opts.ctx, itemMap["output"], opts.tokenEncoding, estOrig, estComp)
						recordProtectedToolContentToTracker(toolTracker, itemMap["output"], turnNum, slotGroup, callID, toolName)
					}
					continue
				}
				// Only compress message items; account for unmutated reasoning / custom tool call history in denominator.
				if itemType != "" && itemType != "message" {
					if itemType == "reasoning" {
						accumulateRawJSONValueTokensWithContext(opts.ctx, itemMap["summary"], opts.tokenEncoding, estOrig, estComp)
						accumulateRawContentTokensWithContext(opts.ctx, itemMap["content"], opts.tokenEncoding, estOrig, estComp)
					} else {
						for _, key := range []string{"name", "arguments", "input", "output", "text"} {
							if key == "output" {
								accumulateResponsesOutputTokensWithContext(opts.ctx, itemMap[key], opts.tokenEncoding, estOrig, estComp)
								continue
							}
							accumulateRawJSONValueTokensWithContext(opts.ctx, itemMap[key], opts.tokenEncoding, estOrig, estComp)
						}
						accumulateRawContentTokensWithContext(opts.ctx, itemMap["content"], opts.tokenEncoding, estOrig, estComp)
					}
					continue
				}
				role, _ := itemMap["role"].(string)
				eligible := role == "system" || role == "user" || (opts.compressDeveloper && role == "developer")
				if !eligible {
					accumulateRawContentTokensWithContext(opts.ctx, itemMap["content"], opts.tokenEncoding, estOrig, estComp)
					continue
				}
				if cacheKeyProtected && (role == "system" || role == "developer") {
					protected = true
					accumulateRawContentTokensWithContext(opts.ctx, itemMap["content"], opts.tokenEncoding, estOrig, estComp)
					continue
				}
				switch content := itemMap["content"].(type) {
				case string:
					if i <= lastCachedInputIdx {
						t := countProxyTokensContext(opts.ctx, content, opts.tokenEncoding)
						*estOrig += t
						*estComp += t
						continue
					}
					target := itemMap
					prevLen := len(*blocks)
					appendProxyTextBlockWithContext(opts.ctx, blocks, role, content, opts.tokenEncoding, reqKeywords, func(v string) { target["content"] = v }, estOrig, estComp)
					setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("input"), jsonIdxStep(i), jsonKeyStep("content"))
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
									t := countProxyTokensContext(opts.ctx, txt, opts.tokenEncoding)
									*estOrig += t
									*estComp += t
									continue
								}
								target := partMap
								prevLen := len(*blocks)
								appendProxyTextBlockWithContext(opts.ctx, blocks, role, txt, opts.tokenEncoding, reqKeywords, func(v string) { target["text"] = v }, estOrig, estComp)
								setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("input"), jsonIdxStep(i), jsonKeyStep("content"), jsonIdxStep(j), jsonKeyStep("text"))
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
			if cacheKeyProtected || lastCachedInputIdx >= 0 {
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
		u := protocol.ExtractResponsesUsage(respBytes)
		return proxyUpstreamUsage{
			PromptTokens:        u.PromptTokens,
			CachedTokens:        u.CachedTokens,
			CacheCreationTokens: u.CacheCreationTokens,
		}
	},
	checkResponseError: protocol.ExtractResponsesOutcomeError,
	newSSESampler:      newOpenAIResponsesSSEUsageSampler,
}

func openAIResponsesProxyHandler(w http.ResponseWriter, r *http.Request) {
	handleStructuredProxy(w, r, openAIResponsesProxyAdapter)
}
