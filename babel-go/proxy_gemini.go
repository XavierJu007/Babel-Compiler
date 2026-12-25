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

	"github.com/XavierJu007/Babel-Compiler/internal/compression"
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

type geminiSSEUsageMeta struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount"`
	PromptTokenSnake        int `json:"prompt_token_count"`
	CachedContentSnake      int `json:"cached_content_token_count"`
}

type geminiSSEPromptFeedback struct {
	BlockReason      string `json:"blockReason"`
	BlockReasonSnake string `json:"block_reason"`
}

func newGeminiSSEUsageSampler() *sseUsageSampler {
	return &sseUsageSampler{
		inspectEvent: func(eventName string, dataLine []byte) sseInspectResult {
			if sseEventNameIsError(eventName) {
				return sseInspectResult{isError: true}
			}
			if len(dataLine) == 0 {
				return sseInspectResult{}
			}
			if !bytes.Contains(dataLine, []byte("finishReason")) &&
				!bytes.Contains(dataLine, []byte("finish_reason")) &&
				!bytes.Contains(dataLine, []byte("usageMetadata")) &&
				!bytes.Contains(dataLine, []byte("usage_metadata")) &&
				!bytes.Contains(dataLine, []byte("promptFeedback")) &&
				!bytes.Contains(dataLine, []byte("prompt_feedback")) &&
				!bytes.Contains(dataLine, []byte(`"error"`)) {
				return sseInspectResult{}
			}
			payload := parseSSEDataPayload(dataLine)
			if payload == nil {
				return sseInspectResult{}
			}
			var evt struct {
				Type       string          `json:"type"`
				Error      json.RawMessage `json:"error"`
				Candidates []struct {
					FinishReason      string `json:"finishReason"`
					FinishReasonSnake string `json:"finish_reason"`
				} `json:"candidates"`
				PromptFeedback      *geminiSSEPromptFeedback `json:"promptFeedback"`
				PromptFeedbackSnake *geminiSSEPromptFeedback `json:"prompt_feedback"`
				UsageMetadata       *geminiSSEUsageMeta      `json:"usageMetadata"`
				UsageMetadataSnake  *geminiSSEUsageMeta      `json:"usage_metadata"`
			}
			if json.Unmarshal(payload, &evt) != nil {
				return sseInspectResult{decodedJSON: true}
			}
			res := sseInspectResult{decodedJSON: true}
			if evt.Type == "error" || isRawJSONNonEmptyError(evt.Error) {
				res.isError = true
				return res
			}
			for _, c := range evt.Candidates {
				if strings.TrimSpace(c.FinishReason) != "" || strings.TrimSpace(c.FinishReasonSnake) != "" {
					res.terminal = true
					break
				}
			}
			if !res.terminal {
				for _, fb := range []*geminiSSEPromptFeedback{evt.PromptFeedback, evt.PromptFeedbackSnake} {
					if fb != nil && (strings.TrimSpace(fb.BlockReason) != "" || strings.TrimSpace(fb.BlockReasonSnake) != "") {
						res.terminal = true
						break
					}
				}
			}
			for _, meta := range []*geminiSSEUsageMeta{evt.UsageMetadata, evt.UsageMetadataSnake} {
				if meta == nil {
					continue
				}
				pt := meta.PromptTokenCount
				ct := meta.CachedContentTokenCount
				if pt <= 0 && meta.PromptTokenSnake > 0 {
					pt = meta.PromptTokenSnake
					ct = meta.CachedContentSnake
				}
				if pt > 0 {
					if ct < 0 {
						ct = 0
					}
					res.usage = proxyUpstreamUsage{
						PromptTokens: pt,
						CachedTokens: ct,
					}
				}
			}
			return res
		},
	}
}

func geminiHasCallerAuth(r *http.Request) bool {
	if r == nil {
		return false
	}
	if hasEffectiveRequestHeader(r.Header, "x-goog-api-key") || hasEffectiveRequestHeader(r.Header, "Authorization") {
		return true
	}
	if r.URL == nil {
		return false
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

var geminiNonTextPartKeys = []string{
	"inlineData", "inline_data",
	"fileData", "file_data",
	"functionCall", "function_call",
	"functionResponse", "function_response",
	"executableCode", "executable_code",
	"codeExecutionResult", "code_execution_result",
	"thoughtSignature", "thought_signature",
}

func geminiPartHasThoughtSignature(part map[string]any) bool {
	if part == nil {
		return false
	}
	for _, sigKey := range []string{"thoughtSignature", "thought_signature"} {
		if v, exists := part[sigKey]; exists && v != nil {
			if s, ok := v.(string); ok && s == "" {
				continue
			}
			return true
		}
	}
	return false
}

func geminiPartIsText(part map[string]any) (string, bool) {
	if part == nil {
		return "", false
	}
	if thought, ok := part["thought"].(bool); ok && thought {
		return "", false
	}
	for _, nonTextKey := range geminiNonTextPartKeys {
		if _, exists := part[nonTextKey]; exists {
			return "", false
		}
	}
	txt, ok := part["text"].(string)
	return txt, ok
}

func collectGeminiMCPContentSlice(
	ctx context.Context,
	contentArr []any,
	basePath []jsonPathStep,
	canCompact, skipCacheControl bool,
	encoding, distillMode string,
	epoch int,
	skipLocal bool,
	turnNum, slotGroup int,
	callID, toolName string,
	fileTarget compression.FileReadTarget,
	cmdTarget compression.CommandTarget,
	toolTracker *proxyToolResultTracker,
	blocks *[]proxyTextBlock,
	estOrig, estComp *int,
) {
	for subIdx, rawSub := range contentArr {
		subMap, ok := rawSub.(map[string]any)
		if !ok {
			accumulateRawJSONValueTokensWithContext(ctx, rawSub, encoding, estOrig, estComp)
			continue
		}
		subType, _ := subMap["type"].(string)
		if subType == "text" {
			if txt, ok := subMap["text"].(string); ok {
				subProtected := !canCompact || (skipCacheControl && hasCacheControl(subMap)) || geminiPartHasThoughtSignature(subMap)
				if !subProtected {
					targetSub := subMap
					prevLen := len(*blocks)
					appendProxyToolResultBlockWithEpochAndTargetsContext(ctx, blocks, toolTracker, txt, encoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget, func(v string) { targetSub["text"] = v }, estOrig, estComp)
					setLastBlockJSONPath(blocks, prevLen, appendJSONPath(basePath, jsonIdxStep(subIdx), jsonKeyStep("text"))...)
				} else {
					t := countProxyTokensContext(ctx, txt, encoding)
					*estOrig += t
					*estComp += t
					toolTracker.recordWithTargets(txt, turnNum, slotGroup, callID, toolName, "", -1, fileTarget, cmdTarget)
				}
				continue
			}
		}
		if subType != "image" && subType != "audio" {
			accumulateRawJSONValueTokensWithContext(ctx, subMap, encoding, estOrig, estComp)
		}
	}
}

func collectGeminiSystemParts(sysObj map[string]any, skipProtect bool, encoding string, protected *bool, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	collectGeminiSystemPartsWithContext(context.Background(), "", sysObj, skipProtect, encoding, protected, blocks, estOrig, estComp)
}

func collectGeminiSystemPartsWithContext(ctx context.Context, sysKey string, sysObj map[string]any, skipProtect bool, encoding string, protected *bool, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	if sysObj == nil {
		return
	}
	parts, ok := sysObj["parts"].([]any)
	if !ok {
		return
	}
	for partIdx, rawPart := range parts {
		partMap, ok := rawPart.(map[string]any)
		if !ok {
			continue
		}
		txt, ok := geminiPartIsText(partMap)
		if !ok {
			if rawTxt, hasTxt := partMap["text"].(string); hasTxt && rawTxt != "" {
				t := countProxyTokensContext(ctx, rawTxt, encoding)
				*estOrig += t
				*estComp += t
			}
			continue
		}
		if skipProtect {
			*protected = true
			t := countProxyTokensContext(ctx, txt, encoding)
			*estOrig += t
			*estComp += t
			continue
		}
		target := partMap
		prevLen := len(*blocks)
		appendProxyTextBlockWithContext(ctx, blocks, "system", txt, encoding, nil, func(v string) { target["text"] = v }, estOrig, estComp)
		if sysKey != "" {
			setLastBlockJSONPath(blocks, prevLen, jsonKeyStep(sysKey), jsonKeyStep("parts"), jsonIdxStep(partIdx), jsonKeyStep("text"))
		}
	}
}

func collectGeminiToolsBlocks(ctx context.Context, tools []any, skipProtect, compressToolDescs bool, encoding string, protected *bool, blocks *[]proxyTextBlock, estOrig, estComp *int) {
	minRunes := snapshotProxyPolicy().MinRunes
	if compressToolDescs && minToolDescriptionRunes < minRunes {
		minRunes = minToolDescriptionRunes
	}
	for toolIdx, rawTool := range tools {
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
			for declIdx, rawDecl := range decls {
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
						t := countProxyTokensContext(ctx, desc, encoding)
						*estOrig += t
						*estComp += t
					} else {
						target := declMap
						prevLen := len(*blocks)
						appendProxyTextBlockWithMinRunesContext(ctx, blocks, label, desc, encoding, minRunes, nil, func(v string) { target["description"] = v }, estOrig, estComp)
						setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("tools"), jsonIdxStep(toolIdx), jsonKeyStep(declKey), jsonIdxStep(declIdx), jsonKeyStep("description"))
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
				collectGeminiSystemPartsWithContext(opts.ctx, sysKey, sysObj, cachedProtected, opts.tokenEncoding, &protected, blocks, estOrig, estComp)
			}
		}

		if contents, ok := payload["contents"].([]any); ok {
			gemTurns := geminiLogicalTurns(contents)
			protectedToolTurns := protectedIndicesFromLogicalTurns(gemTurns, opts.keepRecentTurns())
			toolTurnNums := toolTurnNumbersFromLogicalTurns(gemTurns)
			toolTracker := newProxyToolResultTrackerWithMode(opts.compressToolResults && !cachedProtected, opts.toolResultDistill)
			fileTargets := newToolCallFileTargetIndex()
			cmdTargets := newToolCallCommandTargetIndex()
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
				for partIdx, rawPart := range parts {
					partMap, ok := rawPart.(map[string]any)
					if !ok {
						continue
					}
					fnCall, hasFnCall := partMap["functionCall"].(map[string]any)
					if !hasFnCall {
						fnCall, hasFnCall = partMap["function_call"].(map[string]any)
					}
					if hasFnCall {
						cid, _ := fnCall["id"].(string)
						name, _ := fnCall["name"].(string)
						if name != "" {
							fileTargets.recordCall(cid, name, fnCall["args"])
							cmdTargets.recordCall(cid, name, fnCall["args"])
						}
						accumulateRawJSONValueTokensWithContext(opts.ctx, fnCall["name"], opts.tokenEncoding, estOrig, estComp)
						accumulateRawJSONValueTokensWithContext(opts.ctx, fnCall["args"], opts.tokenEncoding, estOrig, estComp)
						continue
					}
					fnRespKey := "functionResponse"
					fnResp, hasFnResp := partMap[fnRespKey].(map[string]any)
					if !hasFnResp {
						fnRespKey = "function_response"
						fnResp, hasFnResp = partMap[fnRespKey].(map[string]any)
					}
					if hasFnResp {
						slotGroup++
						callID, _ := fnResp["id"].(string)
						toolName, _ := fnResp["name"].(string)
						fileTarget := fileTargets.lookup(callID, toolName)
						cmdTarget := cmdTargets.lookup(callID, toolName)
						turnNum := toolTurnNums[idx]
						partSigned := geminiPartHasThoughtSignature(partMap) || geminiPartHasThoughtSignature(fnResp)
						canCompact := opts.compressToolResults && !cachedProtected && !protectedToolTurns[idx] && !partSigned
						epoch := 0
						distillMode := ""
						skipLocal := false
						if canCompact {
							epoch = distillableToolEpochs[idx]
							if epoch > 0 {
								distillMode = opts.toolResultDistill
							}
							skipLocal = opts.toolResultDistill == "epoch" && epoch == 0
						}
						fnRespBasePath := []jsonPathStep{jsonKeyStep("contents"), jsonIdxStep(idx), jsonKeyStep("parts"), jsonIdxStep(partIdx), jsonKeyStep(fnRespKey)}
						if respObj, ok := fnResp["response"].(map[string]any); ok {
							keys := make([]string, 0, len(respObj))
							for k := range respObj {
								keys = append(keys, k)
							}
							sort.Strings(keys)
							for _, k := range keys {
								switch fieldVal := respObj[k].(type) {
								case string:
									if canCompact {
										targetObj := respObj
										fieldKey := k
										prevLen := len(*blocks)
										appendProxyToolResultBlockWithEpochAndTargetsContext(opts.ctx, blocks, toolTracker, fieldVal, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget, func(v string) { targetObj[fieldKey] = v }, estOrig, estComp)
										setLastBlockJSONPath(blocks, prevLen, appendJSONPath(fnRespBasePath, jsonKeyStep("response"), jsonKeyStep(fieldKey))...)
									} else {
										t := countProxyTokensContext(opts.ctx, fieldVal, opts.tokenEncoding)
										*estOrig += t
										*estComp += t
										toolTracker.recordWithTargets(fieldVal, turnNum, slotGroup, callID, toolName, "", -1, fileTarget, cmdTarget)
									}
								case map[string]any:
									if k == "result" {
										if contentArr, okContent := fieldVal["content"].([]any); okContent {
											resKeys := make([]string, 0, len(fieldVal))
											for rk := range fieldVal {
												resKeys = append(resKeys, rk)
											}
											sort.Strings(resKeys)
											for _, rk := range resKeys {
												if rk == "content" {
													collectGeminiMCPContentSlice(opts.ctx, contentArr, appendJSONPath(fnRespBasePath, jsonKeyStep("response"), jsonKeyStep("result"), jsonKeyStep("content")), canCompact, opts.skipCacheControl, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget, toolTracker, blocks, estOrig, estComp)
												} else {
													accumulateRawJSONValueTokensWithContext(opts.ctx, fieldVal[rk], opts.tokenEncoding, estOrig, estComp)
												}
											}
											continue
										}
									}
									accumulateRawJSONValueTokensWithContext(opts.ctx, fieldVal, opts.tokenEncoding, estOrig, estComp)
								case []any:
									if k == "content" {
										collectGeminiMCPContentSlice(opts.ctx, fieldVal, appendJSONPath(fnRespBasePath, jsonKeyStep("response"), jsonKeyStep("content")), canCompact, opts.skipCacheControl, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget, toolTracker, blocks, estOrig, estComp)
									} else {
										accumulateRawJSONValueTokensWithContext(opts.ctx, fieldVal, opts.tokenEncoding, estOrig, estComp)
									}
								default:
									accumulateRawJSONValueTokensWithContext(opts.ctx, fieldVal, opts.tokenEncoding, estOrig, estComp)
								}
							}
						}
						if fnParts, ok := fnResp["parts"].([]any); ok {
							for fnPartIdx, rawFnPart := range fnParts {
								subPartMap, ok := rawFnPart.(map[string]any)
								if !ok {
									continue
								}
								if txt, isText := geminiPartIsText(subPartMap); isText {
									if canCompact {
										targetSub := subPartMap
										prevLen := len(*blocks)
										appendProxyToolResultBlockWithEpochAndTargetsContext(opts.ctx, blocks, toolTracker, txt, opts.tokenEncoding, distillMode, epoch, skipLocal, turnNum, slotGroup, callID, toolName, fileTarget, cmdTarget, func(v string) { targetSub["text"] = v }, estOrig, estComp)
										setLastBlockJSONPath(blocks, prevLen, appendJSONPath(fnRespBasePath, jsonKeyStep("parts"), jsonIdxStep(fnPartIdx), jsonKeyStep("text"))...)
									} else {
										t := countProxyTokensContext(opts.ctx, txt, opts.tokenEncoding)
										*estOrig += t
										*estComp += t
										toolTracker.recordWithTargets(txt, turnNum, slotGroup, callID, toolName, "", -1, fileTarget, cmdTarget)
									}
									continue
								}
								if rawTxt, hasTxt := subPartMap["text"].(string); hasTxt && rawTxt != "" {
									t := countProxyTokensContext(opts.ctx, rawTxt, opts.tokenEncoding)
									*estOrig += t
									*estComp += t
								}
							}
						}
						continue
					}
					if execCode, ok := partMap["executableCode"]; ok {
						accumulateRawJSONValueTokensWithContext(opts.ctx, execCode, opts.tokenEncoding, estOrig, estComp)
						continue
					}
					if execCode, ok := partMap["executable_code"]; ok {
						accumulateRawJSONValueTokensWithContext(opts.ctx, execCode, opts.tokenEncoding, estOrig, estComp)
						continue
					}
					if execRes, ok := partMap["codeExecutionResult"]; ok {
						accumulateRawJSONValueTokensWithContext(opts.ctx, execRes, opts.tokenEncoding, estOrig, estComp)
						continue
					}
					if execRes, ok := partMap["code_execution_result"]; ok {
						accumulateRawJSONValueTokensWithContext(opts.ctx, execRes, opts.tokenEncoding, estOrig, estComp)
						continue
					}
					txt, ok := geminiPartIsText(partMap)
					if !ok {
						if rawTxt, hasTxt := partMap["text"].(string); hasTxt && rawTxt != "" {
							t := countProxyTokensContext(opts.ctx, rawTxt, opts.tokenEncoding)
							*estOrig += t
							*estComp += t
						}
						continue
					}
					if !eligible {
						t := countProxyTokensContext(opts.ctx, txt, opts.tokenEncoding)
						*estOrig += t
						*estComp += t
						continue
					}
					target := partMap
					prevLen := len(*blocks)
					appendProxyTextBlockWithContext(opts.ctx, blocks, "user", txt, opts.tokenEncoding, nil, func(v string) { target["text"] = v }, estOrig, estComp)
					setLastBlockJSONPath(blocks, prevLen, jsonKeyStep("contents"), jsonIdxStep(idx), jsonKeyStep("parts"), jsonIdxStep(partIdx), jsonKeyStep("text"))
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
