package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

var anthropicProxyAdapter = proxyProtocolAdapter{
	protocol:           "anthropic",
	missingAuthMessage: "代理请求必须携带最终服务的 x-api-key 或 Authorization；不会使用已保存的编译密钥",
	hasCallerAuth: func(r *http.Request) bool {
		return strings.TrimSpace(r.Header.Get("x-api-key")) != "" || strings.TrimSpace(r.Header.Get("Authorization")) != ""
	},
	resolveTargetURL: func(r *http.Request, p Profile) (string, error) {
		upstreamBase := resolveUpstreamBase(r, "anthropic", p)
		if upstreamBase == "" {
			return "", fmt.Errorf("Anthropic 代理需要 upstream_anthropic / upstream_url 或 X-Upstream-BaseURL；无法从编译请求 URL 推导 Messages 地址")
		}
		targetURL := mergeRequestQuery(buildAnthropicMessagesURL(upstreamBase), r.URL.RawQuery)
		if err := validateOutboundURL(targetURL); err != nil {
			return "", fmt.Errorf("上游地址无效: %v", err)
		}
		return targetURL, nil
	},
	collectBlocks: func(payload map[string]any, opts proxyCollectOptions, blocks *[]proxyTextBlock, estOrig, estComp *int) {
		protected := false
		msgs, hasMsgs := payload["messages"].([]any)
		lastCachedMsgIdx := -1
		if hasMsgs && opts.skipCacheControl {
			for i, m := range msgs {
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
			for i, m := range msgs {
				msgMap, ok := m.(map[string]any)
				if !ok {
					continue
				}
				role, _ := msgMap["role"].(string)
				if role != "user" {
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
					lastCachedPartIdx := -1
					if opts.skipCacheControl {
						for j, part := range content {
							if partMap, ok := part.(map[string]any); ok && hasCacheControl(partMap) {
								lastCachedPartIdx = j
							}
						}
						if lastCachedPartIdx >= 0 {
							protected = true
						}
					}
					for j, part := range content {
						if partMap, ok := part.(map[string]any); ok {
							switch partMap["type"] {
							case "text":
								if txt, ok := partMap["text"].(string); ok {
									if i < lastCachedMsgIdx || j <= lastCachedPartIdx {
										t := countProxyTokens(txt, opts.tokenEncoding)
										*estOrig += t
										*estComp += t
										continue
									}
									target := partMap
									appendProxyTextBlockWithEncoding(blocks, "user", txt, opts.tokenEncoding, nil, func(v string) { target["text"] = v }, estOrig, estComp)
								}
							case "tool_result":
								if opts.compressToolResults && i > lastCachedMsgIdx && j > lastCachedPartIdx && i < len(msgs)-opts.keepRecentTurns() {
									switch tc := partMap["content"].(type) {
									case string:
										target := partMap
										appendProxyToolResultBlockWithEncoding(blocks, tc, opts.tokenEncoding, func(v string) { target["content"] = v }, estOrig, estComp)
									case []any:
										for _, sub := range tc {
											if subMap, ok := sub.(map[string]any); ok && subMap["type"] == "text" {
												if txt, ok := subMap["text"].(string); ok {
													target := subMap
													appendProxyToolResultBlockWithEncoding(blocks, txt, opts.tokenEncoding, func(v string) { target["text"] = v }, estOrig, estComp)
												}
											}
										}
									}
								} else {
									accumulateRawContentTokensWithEncoding(partMap["content"], opts.tokenEncoding, estOrig, estComp)
								}
							}
						}
					}
				}
			}
		}

		if tools, ok := payload["tools"].([]any); ok {
			if messagesHasCache || systemHasCache {
				protected = true
				estimateToolsDescriptionsTokensWithEncoding(tools, opts.tokenEncoding, estOrig, estComp)
			} else if collectToolsBlocksWithEncoding(tools, opts.skipCacheControl, opts.tokenEncoding, blocks, estOrig, estComp) {
				protected = true
			}
		}
		if protected {
			proxyMetrics.cachePrefixProtectedTotal.Add(1)
		}
	},
	prepareHeaders: func(dst, src http.Header) {
		copyProxyRequestHeaders(dst, src)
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
