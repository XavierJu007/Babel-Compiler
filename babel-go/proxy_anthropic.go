package main

import (
	"encoding/json"
	"fmt"
	"net/http"
)

var anthropicProxyAdapter = proxyProtocolAdapter{
	protocol:           "anthropic",
	missingAuthMessage: "代理请求必须携带最终服务的 x-api-key 或 Authorization；不会使用已保存的编译密钥",
	hasCallerAuth: func(r *http.Request) bool {
		return hasEffectiveRequestHeader(r.Header, "x-api-key") || hasEffectiveRequestHeader(r.Header, "Authorization")
	},
	resolveTargetURL: func(r *http.Request, p Profile) (string, error) {
		upstreamBase := resolveUpstreamBase(r, "anthropic", p)
		if upstreamBase == "" {
			return "", fmt.Errorf("%s", missingAnthropicUpstreamMessage(p.Name))
		}
		targetURL := mergeRequestQuery(buildAnthropicMessagesURL(upstreamBase), stripAuthRawQuery(r.URL.RawQuery))
		if err := validateOutboundURL(targetURL); err != nil {
			return "", fmt.Errorf("上游地址无效: %v", err)
		}
		return targetURL, nil
	},
	collectBlocks: func(payload map[string]any, opts proxyCollectOptions, blocks *[]proxyTextBlock, estOrig, estComp *int) {
		protected := false
		// Anthropic automatic prompt caching sets a top-level `cache_control` object
		// on the request payload; protect tools, system, and messages wholesale so
		// Babel never alters the automatic prefix boundary.
		if opts.skipCacheControl && hasCacheControl(payload) {
			if sysVal, ok := payload["system"]; ok {
				accumulateRawContentTokensWithEncoding(sysVal, opts.tokenEncoding, estOrig, estComp)
			}
			if msgs, ok := payload["messages"].([]any); ok {
				for _, m := range msgs {
					if opts.ctx != nil && opts.ctx.Err() != nil {
						return
					}
					if msgMap, ok := m.(map[string]any); ok {
						accumulateRawContentTokensWithEncoding(msgMap["content"], opts.tokenEncoding, estOrig, estComp)
					}
				}
			}
			if tools, ok := payload["tools"].([]any); ok {
				estimateToolsDescriptionsTokensWithContext(opts.ctx, tools, opts.tokenEncoding, estOrig, estComp)
			}
			proxyMetrics.cachePrefixProtectedTotal.Add(1)
			return
		}
		msgs, hasMsgs := payload["messages"].([]any)
		lastCachedMsgIdx := -1
		if hasMsgs && opts.skipCacheControl {
			for i, m := range msgs {
				if opts.ctx != nil && opts.ctx.Err() != nil {
					return
				}
				if msgMap, ok := m.(map[string]any); ok && messageHasCacheControl(msgMap) {
					lastCachedMsgIdx = i
				}
			}
			if lastCachedMsgIdx >= 0 {
				protected = true
			}
		}
		messagesHasCache := lastCachedMsgIdx >= 0

		lastCachedSysIdx := -1
		if sysSlice, ok := payload["system"].([]any); ok && opts.skipCacheControl {
			for i, block := range sysSlice {
				if blockMap, ok := block.(map[string]any); ok && hasCacheControl(blockMap) {
					lastCachedSysIdx = i
				}
			}
			if lastCachedSysIdx >= 0 {
				protected = true
			}
		}
		systemHasCache := lastCachedSysIdx >= 0

		// Anthropic prompt cache prefix hierarchy: tools -> system -> messages.
		// A cache breakpoint on messages protects all of tools and system; a breakpoint
		// on system protects all of tools as well as system[0..lastCachedSysIdx].
		switch sysVal := payload["system"].(type) {
		case string:
			if messagesHasCache {
				t := countProxyTokens(sysVal, opts.tokenEncoding)
				*estOrig += t
				*estComp += t
			} else {
				target := payload
				appendProxyTextBlockWithEncoding(blocks, "system", sysVal, opts.tokenEncoding, nil, func(v string) { target["system"] = v }, estOrig, estComp)
			}
		case []any:
			for i, block := range sysVal {
				if blockMap, ok := block.(map[string]any); ok && blockMap["type"] == "text" {
					if txt, ok := blockMap["text"].(string); ok {
						if messagesHasCache || i <= lastCachedSysIdx {
							t := countProxyTokens(txt, opts.tokenEncoding)
							*estOrig += t
							*estComp += t
							continue
						}
						target := blockMap
						appendProxyTextBlockWithEncoding(blocks, "system", txt, opts.tokenEncoding, nil, func(v string) { target["text"] = v }, estOrig, estComp)
					}
				}
			}
		}

		if hasMsgs {
			anthTurns := anthropicLogicalTurns(msgs)
			protectedToolTurns := protectedIndicesFromLogicalTurns(anthTurns, opts.keepRecentTurns())
			toolTurnNums := toolTurnNumbersFromLogicalTurns(anthTurns)
			toolTracker := newProxyToolResultTrackerWithMode(opts.compressToolResults, opts.toolResultDistill)
			callNames := make(map[string]string)
			slotGroup := 0
			distillableToolEpochs := distillableEpochsFromLogicalTurns(anthTurns, protectedToolTurns, lastCachedMsgIdx, opts.toolResultDistill)
			for i, m := range msgs {
				if opts.ctx != nil && opts.ctx.Err() != nil {
					return
				}
				msgMap, ok := m.(map[string]any)
				if !ok {
					continue
				}
				role, _ := msgMap["role"].(string)
				if role != "user" {
					if role == "assistant" {
						if parts, ok := msgMap["content"].([]any); ok {
							for _, part := range parts {
								if pm, ok := part.(map[string]any); ok && pm["type"] == "tool_use" {
									id, _ := pm["id"].(string)
									name, _ := pm["name"].(string)
									if id != "" && name != "" {
										callNames[id] = name
									}
								}
							}
						}
					}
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
					appendProxyTextBlockWithEncoding(blocks, "user", content, opts.tokenEncoding, nil, func(v string) { target["content"] = v }, estOrig, estComp)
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
							switch partMap["type"] {
							case "text":
								if txt, ok := partMap["text"].(string); ok {
									if i < lastCachedMsgIdx || msgLevelCached || j <= lastCachedPartIdx {
										t := countProxyTokens(txt, opts.tokenEncoding)
										*estOrig += t
										*estComp += t
										continue
									}
									target := partMap
									appendProxyTextBlockWithEncoding(blocks, "user", txt, opts.tokenEncoding, nil, func(v string) { target["text"] = v }, estOrig, estComp)
								}
							case "tool_result":
								slotGroup++
								callID, _ := partMap["tool_use_id"].(string)
								toolName := callNames[callID]
								turnNum := toolTurnNums[i]
								if opts.compressToolResults && i > lastCachedMsgIdx && !msgLevelCached && j > lastCachedPartIdx && !protectedToolTurns[i] {
									epoch := distillableToolEpochs[i]
									distillMode := ""
									if epoch > 0 {
										distillMode = opts.toolResultDistill
									}
									skipLocal := opts.toolResultDistill == "epoch" && epoch == 0
									switch tc := partMap["content"].(type) {
									case string:
										target := partMap
										appendProxyToolResultBlockWithEpoch(blocks, toolTracker, tc, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, func(v string) { target["content"] = v }, estOrig, estComp)
									case []any:
										for _, sub := range tc {
											if subMap, ok := sub.(map[string]any); ok && subMap["type"] == "text" {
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
								} else {
									accumulateRawContentTokensWithEncoding(partMap["content"], opts.tokenEncoding, estOrig, estComp)
									recordProtectedToolContentToTracker(toolTracker, partMap["content"], turnNum, slotGroup, callID, toolName)
								}
							}
						}
					}
				}
			}
			toolTracker.resolveDuplicates(blocks, opts.tokenEncoding)
		}

		if tools, ok := payload["tools"].([]any); ok {
			if messagesHasCache || systemHasCache {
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
		copyProxyRequestHeadersForProtocol(dst, src, "anthropic")
		dst.Set("Content-Type", "application/json")
		if dst.Get("anthropic-version") == "" {
			dst.Set("anthropic-version", "2023-06-01")
		}
	},
	extractUsage: func(respBytes []byte) proxyUpstreamUsage {
		var nonStreamResp struct {
			Usage struct {
				InputTokens              int `json:"input_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(respBytes, &nonStreamResp) == nil {
			u := nonStreamResp.Usage
			return proxyUpstreamUsage{
				PromptTokens:        u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens,
				CachedTokens:        u.CacheReadInputTokens,
				CacheCreationTokens: u.CacheCreationInputTokens,
			}
		}
		return proxyUpstreamUsage{}
	},
	newSSESampler: newAnthropicSSEUsageSampler,
}

func anthropicProxyHandler(w http.ResponseWriter, r *http.Request) {
	handleStructuredProxy(w, r, anthropicProxyAdapter)
}
