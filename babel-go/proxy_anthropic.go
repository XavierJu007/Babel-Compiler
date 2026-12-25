package main

import (
	"fmt"
	"net/http"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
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
				accumulateRawContentTokensWithContext(opts.ctx, sysVal, opts.tokenEncoding, estOrig, estComp)
			}
			if msgs, ok := payload["messages"].([]any); ok {
				for _, m := range msgs {
					if opts.ctx != nil && opts.ctx.Err() != nil {
						return
					}
					if msgMap, ok := m.(map[string]any); ok {
						accumulateRawContentTokensWithContext(opts.ctx, msgMap["content"], opts.tokenEncoding, estOrig, estComp)
					}
				}
			}
			if tools, ok := payload["tools"].([]any); ok && !opts.excludeToolsFromTotals {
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
				t := countProxyTokensContext(opts.ctx, sysVal, opts.tokenEncoding)
				*estOrig += t
				*estComp += t
			} else {
				target := payload
				prevLen := len(*blocks)
				appendProxyTextBlockWithContext(opts.ctx, blocks, "system", sysVal, opts.tokenEncoding, nil, func(v string) { target["system"] = v }, estOrig, estComp)
				setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("system"))
			}
		case []any:
			for i, block := range sysVal {
				if blockMap, ok := block.(map[string]any); ok && blockMap["type"] == "text" {
					if txt, ok := blockMap["text"].(string); ok {
						if messagesHasCache || i <= lastCachedSysIdx {
							t := countProxyTokensContext(opts.ctx, txt, opts.tokenEncoding)
							*estOrig += t
							*estComp += t
							continue
						}
						target := blockMap
						prevLen := len(*blocks)
						appendProxyTextBlockWithContext(opts.ctx, blocks, "system", txt, opts.tokenEncoding, nil, func(v string) { target["text"] = v }, estOrig, estComp)
						setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("system"), jsonIdxStep(i), jsonKeyStep("text"))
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
			fileTargets := newToolCallFileTargetIndex()
			cmdTargets := newToolCallCommandTargetIndex()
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
									if name != "" {
										fileTargets.recordCall(id, name, pm["input"])
										cmdTargets.recordCall(id, name, pm["input"])
									}
								}
							}
						}
					}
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
					appendProxyTextBlockWithContext(opts.ctx, blocks, "user", content, opts.tokenEncoding, nil, func(v string) { target["content"] = v }, estOrig, estComp)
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
							switch partMap["type"] {
							case "text":
								if txt, ok := partMap["text"].(string); ok {
									if i < lastCachedMsgIdx || msgLevelCached || j <= lastCachedPartIdx {
										t := countProxyTokensContext(opts.ctx, txt, opts.tokenEncoding)
										*estOrig += t
										*estComp += t
										continue
									}
									target := partMap
									prevLen := len(*blocks)
									appendProxyTextBlockWithContext(opts.ctx, blocks, "user", txt, opts.tokenEncoding, nil, func(v string) { target["text"] = v }, estOrig, estComp)
									setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("messages"), jsonIdxStep(i), jsonKeyStep("content"), jsonIdxStep(j), jsonKeyStep("text"))
								}
							case "tool_result":
								slotGroup++
								callID, _ := partMap["tool_use_id"].(string)
								toolName := callNames[callID]
								fileTarget := fileTargets.lookup(callID, toolName)
								cmdTarget := cmdTargets.lookup(callID, toolName)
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
										prevLen := len(*blocks)
										appendProxyToolResultBlockWithEpochAndTargetsContext(opts.ctx, blocks, toolTracker, tc, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget, func(v string) { target["content"] = v }, estOrig, estComp)
										setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("messages"), jsonIdxStep(i), jsonKeyStep("content"), jsonIdxStep(j), jsonKeyStep("content"))
									case []any:
										for subIdx, sub := range tc {
											if subMap, ok := sub.(map[string]any); ok {
												if subMap["type"] == "text" {
													if opts.skipCacheControl && hasCacheControl(subMap) {
														t, _ := subMap["text"].(string)
														tok := countProxyTokensContext(opts.ctx, t, opts.tokenEncoding)
														*estOrig += tok
														*estComp += tok
														toolTracker.recordWithTargets(t, turnNum, slotGroup, callID, toolName, "", -1, fileTarget, cmdTarget)
														continue
													}
													if txt, ok := subMap["text"].(string); ok {
														target := subMap
														prevLen := len(*blocks)
														appendProxyToolResultBlockWithEpochAndTargetsContext(opts.ctx, blocks, toolTracker, txt, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget, func(v string) { target["text"] = v }, estOrig, estComp)
														setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("messages"), jsonIdxStep(i), jsonKeyStep("content"), jsonIdxStep(j), jsonKeyStep("content"), jsonIdxStep(subIdx), jsonKeyStep("text"))
													}
												} else if subMap["type"] == "document" || subMap["type"] == "search_result" {
													accumulateContentBlockTokensWithContext(opts.ctx, subMap, opts.tokenEncoding, estOrig, estComp, 0)
												} else if subMap["type"] != "image" {
													accumulateRawJSONValueTokensWithContext(opts.ctx, subMap, opts.tokenEncoding, estOrig, estComp)
												}
											}
										}
									default:
										accumulateRawJSONValueTokensWithContext(opts.ctx, tc, opts.tokenEncoding, estOrig, estComp)
									}
								} else {
									accumulateRawContentTokensWithContext(opts.ctx, partMap["content"], opts.tokenEncoding, estOrig, estComp)
									recordProtectedToolContentToTrackerWithTargets(toolTracker, partMap["content"], turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget)
								}
							default:
								accumulateContentBlockTokensWithContext(opts.ctx, partMap, opts.tokenEncoding, estOrig, estComp, 0)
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
			if messagesHasCache || systemHasCache {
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
		copyProxyRequestHeadersForProtocol(dst, src, "anthropic")
		dst.Set("Content-Type", "application/json")
		if dst.Get("anthropic-version") == "" {
			dst.Set("anthropic-version", "2023-06-01")
		}
	},
	extractUsage: func(respBytes []byte) proxyUpstreamUsage {
		u := protocol.ExtractAnthropicUsage(respBytes)
		return proxyUpstreamUsage{
			PromptTokens:        u.PromptTokens,
			CachedTokens:        u.CachedTokens,
			CacheCreationTokens: u.CacheCreationTokens,
		}
	},
	newSSESampler: newAnthropicSSEUsageSampler,
}

func anthropicProxyHandler(w http.ResponseWriter, r *http.Request) {
	handleStructuredProxy(w, r, anthropicProxyAdapter)
}
