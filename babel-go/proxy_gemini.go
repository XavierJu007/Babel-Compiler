package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/protocol"
)

var (
	geminiQuerySecretRE = regexp.MustCompile(`(?i)([?&](?:key|api_key|api-key|apikey|x-api-key|x-goog-api-key|authorization|token|access_token|auth|secret|sig|signature|password|credential)=)[^&\s"']+`)
	urlUserinfoSecretRE = regexp.MustCompile(`(://)[^/\s@"']+@`)
)

// redactURLQuerySecret 脱敏错误信息或 URL 字符串中的 userinfo 与凭据查询参数。
func redactURLQuerySecret(raw string) string {
	cleaned := urlUserinfoSecretRE.ReplaceAllString(raw, `${1}***[REDACTED]@`)
	return geminiQuerySecretRE.ReplaceAllString(cleaned, `${1}***[REDACTED]`)
}

// isGeminiGeneratePath 匹配 /v1beta/models/<model>:generateContent 与 :streamGenerateContent。
func isGeminiGeneratePath(reqPath string) bool {
	return protocol.IsGeminiGeneratePath(reqPath)
}

func isGeminiStreamGeneratePath(reqPath string) bool {
	return protocol.IsGeminiStreamGeneratePath(reqPath)
}

// buildGeminiProxyURL 将 /v1beta/... 请求路径映射到 Gemini 上游基址，避免重复 /v1beta。
func buildGeminiProxyURL(upstreamBase, reqPath, rawQuery string) (string, error) {
	return protocol.BuildGeminiProxyURL(upstreamBase, reqPath, rawQuery)
}

func extractGeminiUsage(data []byte) proxyUpstreamUsage {
	u := protocol.ExtractGeminiUsage(data)
	return proxyUpstreamUsage{
		PromptTokens:        u.PromptTokens,
		CachedTokens:        u.CachedTokens,
		CacheCreationTokens: u.CacheCreationTokens,
	}
}

func newGeminiSSEUsageSampler() *sseUsageSampler {
	return &sseUsageSampler{
		checkEvent: func(_ string, dataLine []byte) (terminal bool, isError bool) {
			if len(dataLine) == 0 {
				return false, false
			}
			if !bytes.Contains(dataLine, []byte("finishReason")) &&
				!bytes.Contains(dataLine, []byte("finish_reason")) &&
				!bytes.Contains(dataLine, []byte("usageMetadata")) &&
				!bytes.Contains(dataLine, []byte("usage_metadata")) {
				return false, false
			}
			payload := parseSSEDataPayload(dataLine)
			if payload == nil {
				return false, false
			}
			var evt struct {
				Candidates []struct {
					FinishReason      string `json:"finishReason"`
					FinishReasonSnake string `json:"finish_reason"`
				} `json:"candidates"`
				UsageMetadata      json.RawMessage `json:"usageMetadata"`
				UsageMetadataSnake json.RawMessage `json:"usage_metadata"`
			}
			if json.Unmarshal(payload, &evt) != nil {
				return false, false
			}
			for _, c := range evt.Candidates {
				if strings.TrimSpace(c.FinishReason) != "" || strings.TrimSpace(c.FinishReasonSnake) != "" {
					return true, false
				}
			}
			for _, rawUsage := range []json.RawMessage{evt.UsageMetadata, evt.UsageMetadataSnake} {
				trimmed := bytes.TrimSpace(rawUsage)
				if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("{}")) {
					return true, false
				}
			}
			return false, false
		},
		parse: func(line []byte) (proxyUpstreamUsage, bool) {
			if !bytes.Contains(line, []byte("usageMetadata")) {
				return proxyUpstreamUsage{}, false
			}
			payload := parseSSEDataPayload(line)
			if payload == nil {
				return proxyUpstreamUsage{}, false
			}
			u := extractGeminiUsage(payload)
			return u, false
		},
	}
}

func geminiHasCallerAuth(r *http.Request) bool {
	if hasEffectiveRequestHeader(r.Header, "x-goog-api-key") || hasEffectiveRequestHeader(r.Header, "Authorization") {
		return true
	}
	return strings.TrimSpace(r.URL.Query().Get("key")) != ""
}

func geminiResolveTargetURL(r *http.Request, p Profile) (string, error) {
	upstreamBase := resolveUpstreamBase(r, "gemini", p)
	if upstreamBase == "" {
		return "", fmt.Errorf("Babel 透明代理未配置 Gemini 上游（upstream_gemini / upstream_url），不知道把请求转发到哪里。修复：在 Web「设置」页填写「Gemini 上游」（官方为 https://generativelanguage.googleapis.com），或运行 babel -profile %s -upstream-gemini https://generativelanguage.googleapis.com -save-config 后重启；也可用 babel wrap -- gemini 自动配置。也可在请求头携带 X-Upstream-BaseURL。%s",
			firstNonEmpty(strings.TrimSpace(p.Name), "default"), proxyQuickstartDocHint)
	}
	targetURL, err := buildGeminiProxyURL(upstreamBase, r.URL.Path, r.URL.RawQuery)
	if err != nil {
		return "", err
	}
	if err := validateOutboundURL(targetURL); err != nil {
		return "", fmt.Errorf("上游地址无效: %v", err)
	}
	return targetURL, nil
}

func geminiPartIsText(part map[string]any) (string, bool) {
	if part == nil {
		return "", false
	}
	if thought, ok := part["thought"].(bool); ok && thought {
		return "", false
	}
	for _, nonTextKey := range []string{"inlineData", "fileData", "functionCall", "functionResponse", "executableCode", "codeExecutionResult"} {
		if _, exists := part[nonTextKey]; exists {
			return "", false
		}
	}
	txt, ok := part["text"].(string)
	return txt, ok
}

func collectGeminiSystemParts(sysObj map[string]any, skipProtect bool, encoding string, protected *bool, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	if sysObj == nil {
		return
	}
	parts, ok := sysObj["parts"].([]any)
	if !ok {
		return
	}
	for _, rawPart := range parts {
		partMap, ok := rawPart.(map[string]any)
		if !ok {
			continue
		}
		txt, ok := geminiPartIsText(partMap)
		if !ok {
			continue
		}
		if skipProtect {
			*protected = true
			t := countProxyTokens(txt, encoding)
			*estOrig += t
			*estComp += t
			continue
		}
		target := partMap
		appendProxyTextBlockWithEncoding(blocks, "system", txt, encoding, nil, func(v string) { target["text"] = v }, estOrig, estComp)
	}
}

func collectGeminiToolsBlocks(ctx context.Context, tools []any, skipProtect, compressToolDescs bool, encoding string, protected *bool, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	minRunes := snapshotProxyPolicy().MinRunes
	if compressToolDescs && minToolDescriptionRunes < minRunes {
		minRunes = minToolDescriptionRunes
	}
	for _, rawTool := range tools {
		if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
			return
		}
		toolMap, ok := rawTool.(map[string]any)
		if !ok {
			continue
		}
		for _, declKey := range []string{"functionDeclarations", "function_declarations"} {
			decls, ok := toolMap[declKey].([]any)
			if !ok {
				continue
			}
			for _, rawDecl := range decls {
				if len(*blocks) >= maxProxyCollectedBlocks || (ctx != nil && ctx.Err() != nil) {
					return
				}
				declMap, ok := rawDecl.(map[string]any)
				if !ok {
					continue
				}
				name, _ := declMap["name"].(string)
				if name == "" {
					name = "unknown"
				}
				label := capToolLabel("tool:" + name)
				if desc, ok := declMap["description"].(string); ok {
					if skipProtect {
						*protected = true
						t := countProxyTokens(desc, encoding)
						*estOrig += t
						*estComp += t
					} else {
						target := declMap
						appendProxyTextBlockWithMinRunes(blocks, label, desc, encoding, minRunes, nil, func(v string) { target["description"] = v }, estOrig, estComp)
					}
				}
				for _, schemaKey := range []string{"parameters", "parametersJsonSchema", "parameters_json_schema"} {
					if params, ok := declMap[schemaKey].(map[string]any); ok {
						if skipProtect {
							*protected = true
							estimateSchemaDescriptionTokensWithContext(ctx, params, encoding, 0, estOrig, estComp)
						} else {
							collectSchemaBlocksWithMinRunes(ctx, label, params, encoding, minRunes, blocks, estOrig, estComp)
						}
					}
				}
			}
		}
	}
}

var geminiProxyAdapter = proxyProtocolAdapter{
	protocol:           "gemini",
	missingAuthMessage: "Gemini 代理请求必须携带 x-goog-api-key、Authorization 或 ?key=；不会使用已保存的编译密钥",
	hasCallerAuth:      geminiHasCallerAuth,
	resolveTargetURL:   geminiResolveTargetURL,
	collectBlocks: func(payload map[string]any, opts proxyCollectOptions, blocks *[]proxyTextBlock, estOrig, estComp *int) {
		cachedContent, _ := payload["cachedContent"].(string)
		if cachedContent == "" {
			cachedContent, _ = payload["cached_content"].(string)
		}
		cachedProtected := opts.skipCacheControl && strings.TrimSpace(cachedContent) != ""
		protected := false

		for _, sysKey := range []string{"systemInstruction", "system_instruction"} {
			if sysObj, ok := payload[sysKey].(map[string]any); ok {
				collectGeminiSystemParts(sysObj, cachedProtected, opts.tokenEncoding, &protected, blocks, estOrig, estComp)
			}
		}

		if contents, ok := payload["contents"].([]any); ok {
			gemTurns := geminiLogicalTurns(contents)
			protectedToolTurns := protectedIndicesFromLogicalTurns(gemTurns, opts.keepRecentTurns())
			toolTurnNums := toolTurnNumbersFromLogicalTurns(gemTurns)
			toolTracker := newProxyToolResultTrackerWithMode(opts.compressToolResults && !cachedProtected, opts.toolResultDistill)
			slotGroup := 0
			var distillableToolEpochs map[int]int
			if !cachedProtected {
				distillableToolEpochs = distillableEpochsFromLogicalTurns(gemTurns, protectedToolTurns, -1, opts.toolResultDistill)
			}
			for idx, rawItem := range contents {
				if opts.ctx != nil && opts.ctx.Err() != nil {
					return
				}
				itemMap, ok := rawItem.(map[string]any)
				if !ok {
					continue
				}
				role, _ := itemMap["role"].(string)
				eligible := role == "" || role == "user"
				parts, _ := itemMap["parts"].([]any)
				for _, rawPart := range parts {
					partMap, ok := rawPart.(map[string]any)
					if !ok {
						continue
					}
					fnResp, hasFnResp := partMap["functionResponse"].(map[string]any)
					if !hasFnResp {
						fnResp, hasFnResp = partMap["function_response"].(map[string]any)
					}
					if hasFnResp {
						if respObj, ok := fnResp["response"].(map[string]any); ok {
							slotGroup++
							callID, _ := fnResp["id"].(string)
							toolName, _ := fnResp["name"].(string)
							turnNum := toolTurnNums[idx]
							keys := make([]string, 0, len(respObj))
							for k := range respObj {
								keys = append(keys, k)
							}
							sort.Strings(keys)
							if opts.compressToolResults && !cachedProtected && !protectedToolTurns[idx] {
								epoch := distillableToolEpochs[idx]
								distillMode := ""
								if epoch > 0 {
									distillMode = opts.toolResultDistill
								}
								skipLocal := opts.toolResultDistill == "epoch" && epoch == 0
								for _, k := range keys {
									if strVal, ok := respObj[k].(string); ok {
										targetObj := respObj
										fieldKey := k
										appendProxyToolResultBlockWithEpoch(blocks, toolTracker, strVal, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, func(v string) { targetObj[fieldKey] = v }, estOrig, estComp)
									}
								}
							} else {
								for _, k := range keys {
									if strVal, ok := respObj[k].(string); ok {
										t := countProxyTokens(strVal, opts.tokenEncoding)
										*estOrig += t
										*estComp += t
										toolTracker.record(strVal, turnNum, slotGroup, callID, toolName, "", -1)
									}
								}
							}
						}
						continue
					}
					txt, ok := geminiPartIsText(partMap)
					if !ok {
						continue
					}
					if !eligible {
						t := countProxyTokens(txt, opts.tokenEncoding)
						*estOrig += t
						*estComp += t
						continue
					}
					target := partMap
					appendProxyTextBlockWithEncoding(blocks, "user", txt, opts.tokenEncoding, nil, func(v string) { target["text"] = v }, estOrig, estComp)
				}
			}
			toolTracker.resolveDuplicates(blocks, opts.tokenEncoding)
		}

		if tools, ok := payload["tools"].([]any); ok {
			toolOrig, toolComp := estOrig, estComp
			if opts.excludeToolsFromTotals {
				var ignoredOrig, ignoredComp int
				toolOrig, toolComp = &ignoredOrig, &ignoredComp
			}
			collectGeminiToolsBlocks(opts.ctx, tools, cachedProtected, opts.compressToolDescriptions, opts.tokenEncoding, &protected, blocks, toolOrig, toolComp)
		}
		if protected {
			proxyMetrics.cachePrefixProtectedTotal.Add(1)
		}
	},
	prepareHeaders: func(dst, src http.Header) {
		copyProxyRequestHeadersForProtocol(dst, src, "gemini")
		dst.Set("Content-Type", "application/json")
	},
	extractUsage:  extractGeminiUsage,
	newSSESampler: newGeminiSSEUsageSampler,
}

func geminiRouteHandler(w http.ResponseWriter, r *http.Request) {
	if isGeminiGeneratePath(r.URL.Path) {
		handleStructuredProxy(w, r, geminiProxyAdapter)
		return
	}
	proxyMetrics.requestsTotal.Add(1)
	if err := rejectDisallowedLANUpstreamHeader(r); err != nil {
		writeProxyError(w, "gemini", http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if !geminiHasCallerAuth(r) {
		writeProxyError(w, "gemini", http.StatusUnauthorized, "authentication_error", geminiProxyAdapter.missingAuthMessage)
		return
	}
	cfg := loadConfig()
	p, err := resolveProxyProfile(r, cfg)
	if err != nil {
		writeProxyError(w, "gemini", http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	targetURL, err := geminiResolveTargetURL(r, p)
	if err != nil {
		writeProxyError(w, "gemini", http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if isProxySelfTarget(r, targetURL) {
		writeProxyError(w, "gemini", http.StatusLoopDetected, "invalid_request_error", "代理上游地址指向当前 Babel 自身监听地址，已拒绝循环转发")
		return
	}
	reqStartedAt := time.Now()
	proxyMetrics.passthroughTotal.Add(1)
	status := streamPassthroughBodyWithStatus(w, r, "gemini", targetURL, "passthrough", r.Body, r.ContentLength, nil)
	if status < 200 || status >= 300 {
		emitProxyTerminalLog("gemini", "upstream_error", 0, 0, 0, 0, status, time.Since(reqStartedAt).Milliseconds())
	}
}
