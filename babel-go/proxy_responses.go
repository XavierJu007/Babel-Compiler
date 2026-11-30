package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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
		return strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.Header.Get("api-key")) != ""
	},
	resolveTargetURL: func(r *http.Request, p Profile) (string, error) {
		upstreamBase := resolveUpstreamBase(r, "openai", p)
		if upstreamBase == "" {
			upstreamBase = inferOpenAIBaseFromCompilerURL(p.BaseURL)
		}
		if upstreamBase == "" {
			return "", fmt.Errorf("OpenAI Responses 代理需要 upstream_openai / upstream_url 或 X-Upstream-BaseURL")
		}
		targetURL := mergeRequestQuery(buildOpenAIResponsesURL(upstreamBase), r.URL.RawQuery)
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
		if instr, ok := payload["instructions"].(string); ok {
			if cacheKeyProtected {
				protected = true
				t := estimateTokensBPE(instr)
				*estOrig += t
				*estComp += t
			} else {
				target := payload
				appendProxyTextBlock(blocks, "system", instr, reqKeywords, func(v string) { target["instructions"] = v }, estOrig, estComp)
			}
		}
		switch inputVal := payload["input"].(type) {
		case string:
			target := payload
			appendProxyTextBlock(blocks, "user", inputVal, reqKeywords, func(v string) { target["input"] = v }, estOrig, estComp)
		case []any:
			lastCachedInputIdx := -1
			if opts.skipCacheControl {
				for i, item := range inputVal {
					if itemMap, ok := item.(map[string]any); ok && messageHasCacheControl(itemMap) {
						lastCachedInputIdx = i
					}
				}
				if lastCachedInputIdx >= 0 {
					protected = true
				}
			}
			for i, item := range inputVal {
				itemMap, ok := item.(map[string]any)
				if !ok {
					continue
				}
				itemType, _ := itemMap["type"].(string)
				if itemType == "function_call_output" {
					if opts.compressToolResults && i > lastCachedInputIdx && i < len(inputVal)-opts.keepRecentTurns() {
						switch outVal := itemMap["output"].(type) {
						case string:
							target := itemMap
							appendProxyToolResultBlock(blocks, outVal, func(v string) { target["output"] = v }, estOrig, estComp)
						case []any:
							for _, sub := range outVal {
								if subMap, ok := sub.(map[string]any); ok {
									subType, _ := subMap["type"].(string)
									if subType == "input_text" || subType == "text" {
										if txt, ok := subMap["text"].(string); ok {
											target := subMap
											appendProxyToolResultBlock(blocks, txt, func(v string) { target["text"] = v }, estOrig, estComp)
										}
									}
								}
							}
						}
					} else if outStr, ok := itemMap["output"].(string); ok {
						t := estimateTokensBPE(outStr)
						*estOrig += t
						*estComp += t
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
						t := estimateTokensBPE(contentStr)
						*estOrig += t
						*estComp += t
					}
					continue
				}
				if cacheKeyProtected && (role == "system" || role == "developer") {
					protected = true
					accumulateRawContentTokens(itemMap["content"], estOrig, estComp)
					continue
				}
				switch content := itemMap["content"].(type) {
				case string:
					if i <= lastCachedInputIdx {
						t := estimateTokensBPE(content)
						*estOrig += t
						*estComp += t
						continue
					}
					target := itemMap
					appendProxyTextBlock(blocks, role, content, reqKeywords, func(v string) { target["content"] = v }, estOrig, estComp)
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
						partMap, ok := part.(map[string]any)
						if !ok {
							continue
						}
						partType, _ := partMap["type"].(string)
						if partType == "input_text" || partType == "text" {
							if txt, ok := partMap["text"].(string); ok {
								if i < lastCachedInputIdx || j <= lastCachedPartIdx {
									t := estimateTokensBPE(txt)
									*estOrig += t
									*estComp += t
									continue
								}
								target := partMap
								appendProxyTextBlock(blocks, role, txt, reqKeywords, func(v string) { target["text"] = v }, estOrig, estComp)
							}
						}
					}
				}
			}
		}
		if tools, ok := payload["tools"].([]any); ok {
			if cacheKeyProtected {
				protected = true
				estimateToolsDescriptionsTokens(tools, estOrig, estComp)
			} else if collectToolsBlocksWithOptions(tools, opts.skipCacheControl, blocks, estOrig, estComp) {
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
