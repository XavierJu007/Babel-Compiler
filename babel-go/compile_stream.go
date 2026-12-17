package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// streamHooks 让生成流水线把进度推给 SSE 连接，同时保持与
// generateBabelCandidate 完全一致的语义与结构校验。
type streamHooks struct {
	onStage func(stage string)
	onDelta func(chunk string)
	onReset func()
}

func parseSSEStreamError(raw json.RawMessage, baseURL string) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var errObj struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
		Status  int    `json:"status"`
	}
	statusCode := 0
	detail := ""
	if json.Unmarshal(raw, &errObj) == nil {
		detail = strings.TrimSpace(errObj.Message)
		if detail == "" {
			detail = strings.TrimSpace(errObj.Type)
		}
		statusCode = errObj.Status
		switch v := errObj.Code.(type) {
		case float64:
			if v >= 400 && v <= 599 {
				statusCode = int(v)
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 400 && n <= 599 {
				statusCode = n
			}
		}
	} else {
		var errStr string
		if json.Unmarshal(raw, &errStr) == nil {
			detail = strings.TrimSpace(errStr)
		}
	}
	if detail == "" {
		detail = redactUpstreamErrorExcerpt(raw)
	} else {
		detail = redactSecrets(redactURLQuerySecret(detail))
	}
	if statusCode >= 400 && statusCode <= 599 {
		return &upstreamAPIError{
			StatusCode: statusCode,
			TargetURL:  sanitizeURLForDisplay(compilerRequestURL(baseURL)),
			SafeBody:   detail,
		}
	}
	return fmt.Errorf("模型流式响应错误: %s", detail)
}

// callLLMStreamContext 以 SSE 方式请求模型并逐帧回调增量文本。
// 返回累计正文与 finish_reason；非 stop 的结束原因沿用既有防截断规则。
func callLLMStreamContext(ctx context.Context, p Profile, sysPrompt, userPrompt string, temp float64, maxTokens int, onDelta func(string)) (string, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if p.APIKey == "" {
		return "", "", fmt.Errorf("当前配置方案 [%s] 未设置 API Key", p.Name)
	}
	resolvedKey, err := resolveAPIKeyValue(p.APIKey)
	if err != nil {
		return "", "", err
	}
	p = effectiveCompilerProfile(p)

	reqBody := map[string]any{
		"model": p.Model,
		"messages": []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": userPrompt},
		},
		"temperature": temp,
		"stream":      true,
	}
	if maxTokens > 0 {
		reqBody["max_tokens"] = maxTokens
	}
	applyThinkingControls(reqBody, p)
	jsonBytes, _ := json.Marshal(reqBody)

	req, err := http.NewRequestWithContext(withActiveServerSelfLoopGuard(ctx), "POST", compilerRequestURL(p.BaseURL), strings.NewReader(string(jsonBytes)))
	if err != nil {
		return "", "", sanitizeOutboundError(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+resolvedKey)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := newOutboundHTTPClient(compilerStreamHTTPTimeout()).Do(req)
	if err != nil {
		return "", "", sanitizeOutboundError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamErrorExcerptBytes+1))
		safeErrBody := redactSecrets(redactURLQuerySecret(strings.TrimSpace(truncateUTF8Bytes(raw, maxUpstreamErrorExcerptBytes))))
		var retryAfter time.Duration
		if resp.StatusCode == http.StatusTooManyRequests {
			retryAfter = parseRetryAfterHeader(resp.Header.Get("Retry-After"), time.Now())
		}
		return "", "", &upstreamAPIError{
			StatusCode: resp.StatusCode,
			TargetURL:  sanitizeURLForDisplay(compilerRequestURL(p.BaseURL)),
			SafeBody:   safeErrBody,
			RetryAfter: retryAfter,
		}
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxModelResponseBytes+1))
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", "", ctxErr
			}
			return "", "", fmt.Errorf("读取模型响应失败: %w", err)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", "", ctxErr
		}
		if len(bodyBytes) > maxModelResponseBytes {
			return "", "", fmt.Errorf("模型响应超过 %d 字节上限，未解析或采用", maxModelResponseBytes)
		}
		var result struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Message      struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(bodyBytes, &result); err != nil || len(result.Choices) == 0 {
			return "", "", fmt.Errorf("解析响应失败: %s", redactUpstreamErrorExcerpt(bodyBytes))
		}
		msgContent := result.Choices[0].Message.Content
		promptTok := result.Usage.PromptTokens
		if promptTok <= 0 {
			promptTok = estimateTokensBPE(sysPrompt + "\n" + userPrompt)
		}
		compTok := result.Usage.CompletionTokens
		if compTok <= 0 {
			compTok = estimateTokensBPE(msgContent)
		}
		recordModelCallUsageContextWithProfile(ctx, p, promptTok, compTok)
		if msgContent != "" && onDelta != nil {
			onDelta(msgContent)
		}
		finish := result.Choices[0].FinishReason
		if finish != "" && finish != "stop" {
			return msgContent, finish, fmt.Errorf("模型响应未完整结束: finish_reason=%s", finish)
		}
		return msgContent, finish, nil
	}

	var content strings.Builder
	finishReason := ""
	sawDone := false
	streamPromptTok := 0
	streamCompletionTok := 0
	total := 0
	// Bound total raw bytes read from the upstream SSE stream so an unterminated
	// line or endless comments cannot exceed maxModelResponseBytes in memory.
	rawBytesRead := 0
	limitedBody := io.LimitReader(resp.Body, maxModelResponseBytes+1)
	reader := bufio.NewReaderSize(limitedBody, 64*1024)
	for {
		line, readErr := reader.ReadString('\n')
		rawBytesRead += len(line)
		if rawBytesRead > maxModelResponseBytes {
			return content.String(), finishReason, fmt.Errorf("模型响应超过 %d 字节上限，未解析或采用", maxModelResponseBytes)
		}
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "data:") {
			payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if payload == "[DONE]" {
				sawDone = true
				break
			}
			var chunk struct {
				Error   json.RawMessage `json:"error"`
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
					FinishReason string `json:"finish_reason"`
				} `json:"choices"`
				Usage struct {
					PromptTokens     int `json:"prompt_tokens"`
					CompletionTokens int `json:"completion_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal([]byte(payload), &chunk) == nil {
				if err := parseSSEStreamError(chunk.Error, p.BaseURL); err != nil {
					return content.String(), finishReason, err
				}
				if chunk.Usage.PromptTokens > 0 {
					streamPromptTok = chunk.Usage.PromptTokens
				}
				if chunk.Usage.CompletionTokens > 0 {
					streamCompletionTok = chunk.Usage.CompletionTokens
				}
				if len(chunk.Choices) > 0 {
					if delta := chunk.Choices[0].Delta.Content; delta != "" {
						total += len(delta)
						if total > maxModelResponseBytes {
							return content.String(), finishReason, fmt.Errorf("模型响应超过 %d 字节上限，未解析或采用", maxModelResponseBytes)
						}
						content.WriteString(delta)
						if onDelta != nil {
							onDelta(delta)
						}
					}
					if finish := chunk.Choices[0].FinishReason; finish != "" {
						finishReason = finish
					}
				}
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return content.String(), finishReason, ctxErr
			}
			return content.String(), finishReason, sanitizeOutboundError(readErr)
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return content.String(), finishReason, ctxErr
	}
	if streamPromptTok <= 0 {
		streamPromptTok = estimateTokensBPE(sysPrompt + "\n" + userPrompt)
	}
	if streamCompletionTok <= 0 {
		streamCompletionTok = estimateTokensBPE(content.String())
	}
	recordModelCallUsageContextWithProfile(ctx, p, streamPromptTok, streamCompletionTok)
	if finishReason != "" && finishReason != "stop" {
		return content.String(), finishReason, fmt.Errorf("模型响应未完整结束: finish_reason=%s", finishReason)
	}
	if !sawDone && finishReason != "stop" {
		return content.String(), finishReason, fmt.Errorf("模型流式响应异常中断: 未收到结束标记 [DONE] 或 finish_reason=stop")
	}
	return content.String(), finishReason, nil
}

// generateBabelCandidateStream 与 generateBabelCandidate 同构：
// 主生成流式推送；需要一次有界重组时先发 reset，再推送最终候选。
func generateBabelCandidateStream(ctx context.Context, p Profile, dialect Dialect, original string, hooks streamHooks) (string, error) {
	return generateBabelCandidateStreamWithHint(ctx, p, dialect, original, "", hooks)
}

func finalizeStreamCandidate(original, raw string, hooks streamHooks) (string, []string) {
	candidate := unwrapBareMarkdownFence(original, compactDSL(raw))
	if strings.TrimSpace(candidate) == "" {
		return "", nil
	}
	issues := babelStructureIssues(original, candidate)
	if len(issues) == 1 && len(inheritedOutlineTitles(original, candidate)) == 0 {
		if normalized, ok := normalizeBulletsToBabelTree(original, candidate); ok {
			candidate = normalized
			issues = nil
		}
	}
	if len(issues) == 0 && candidate != raw && hooks.onDelta != nil {
		if hooks.onReset != nil {
			hooks.onReset()
		}
		hooks.onDelta(candidate)
	}
	return candidate, issues
}

func generateBabelCandidateStreamWithHint(ctx context.Context, p Profile, dialect Dialect, original, chunkHint string, hooks streamHooks) (string, error) {
	data, _ := json.Marshal(babelCompilerInput{Original: original, DomainGuidance: dialect.Guidance, ChunkHint: chunkHint})
	raw, _, err := callLLMStreamContext(ctx, p, dialect.Prompt, string(data), 0.1, 0, func(delta string) {
		if hooks.onDelta != nil {
			hooks.onDelta(delta)
		}
	})
	if err != nil {
		return compactDSL(raw), err
	}
	candidate, issues := finalizeStreamCandidate(original, raw, hooks)
	if candidate == "" {
		return "", fmt.Errorf("编译服务返回空候选")
	}
	if len(issues) == 0 {
		return candidate, nil
	}
	if err := ctx.Err(); err != nil {
		return candidate, err
	}

	if hooks.onReset != nil {
		hooks.onReset()
	}
	if hooks.onStage != nil {
		hooks.onStage("rewriting")
	}
	data, _ = json.Marshal(babelCompilerInput{Original: original, DomainGuidance: dialect.Guidance, Candidate: candidate, ChunkHint: chunkHint})
	raw, _, err = callLLMStreamContext(ctx, p, dialect.Prompt+"\n\n"+rewriteInstructionFor(original), string(data), 0.1, 0, func(delta string) {
		if hooks.onDelta != nil {
			hooks.onDelta(delta)
		}
	})
	if err != nil {
		if strings.TrimSpace(raw) != "" {
			candidate = compactDSL(raw)
		}
		return candidate, err
	}
	rewritten, issues := finalizeStreamCandidate(original, raw, hooks)
	if rewritten == "" {
		return candidate, fmt.Errorf("重组服务返回空候选")
	}
	candidate = rewritten
	if len(issues) > 0 {
		if candidate != raw && hooks.onDelta != nil {
			if hooks.onReset != nil {
				hooks.onReset()
			}
			hooks.onDelta(candidate)
		}
		return candidate, &ValidationError{Validation: newValidation("failed", "local_checks",
			"表达结构未达标："+strings.Join(issues, "；")+"；已尝试重组 1 次，未作为巴别语接受。")}
	}
	return candidate, nil
}

type compileStreamWriter struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	flusher http.Flusher
	onFail  func()
	failed  bool
}

func newCompileStreamWriter(w http.ResponseWriter, onFail func()) *compileStreamWriter {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, _ := w.(http.Flusher)
	return &compileStreamWriter{w: w, flusher: flusher, onFail: onFail}
}

func (s *compileStreamWriter) emit(event string, payload any) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		return false
	}
	data, err := json.Marshal(payload)
	if err != nil {
		s.failed = true
		if s.onFail != nil {
			s.onFail()
		}
		return false
	}
	rc := http.NewResponseController(s.w)
	_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		s.failed = true
		if s.onFail != nil {
			s.onFail()
		}
		return false
	}
	if err := rc.Flush(); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			if s.flusher != nil {
				s.flusher.Flush()
			}
		} else {
			s.failed = true
			if s.onFail != nil {
				s.onFail()
			}
			return false
		}
	}
	return true
}

// compileStreamHandler 是 POST /api/compile/stream：
// 生成阶段流式输出，校验阶段只推送 stage，最后给出完整 CompileResp 或错误。
func compileStreamHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		json.NewEncoder(w).Encode(map[string]string{"detail": "仅支持 POST"})
		return
	}
	var req CompileReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"detail": "无效请求"})
		return
	}

	streamCtx, cancelStream := context.WithCancel(withModelCallOrigin(r.Context(), modelCallOriginManualWorkbench, "", ""))
	defer cancelStream()
	stream := newCompileStreamWriter(w, cancelStream)
	startedAt := time.Now()
	failResp := func(message string, out CompileResp) {
		payload := map[string]any{"error": message}
		if out.Compiled != "" {
			payload["candidate"] = out.Compiled
			payload["compiled"] = out.Compiled
			payload["dialect"] = out.Dialect
			payload["cache_hit"] = out.CacheHit
			payload["elapsed_ms"] = out.ElapsedMs
			payload["stats"] = out.Stats
			if out.Strategy != "" {
				payload["strategy"] = out.Strategy
			}
		}
		if out.Validation.Status != "" {
			payload["validation"] = out.Validation
		}
		stream.emit("error", payload)
	}
	fail := func(message string) {
		failResp(message, CompileResp{})
	}

	if strings.TrimSpace(req.Text) == "" {
		fail("编译文本不能为空")
		return
	}
	if !utf8.ValidString(req.Text) {
		fail("编译文本不是有效 UTF-8")
		return
	}
	cfg := loadConfig()
	p, err := resolveCompileProfile(cfg, req)
	if err != nil {
		fail(err.Error())
		return
	}
	streamCtx = withPrimaryProfile(streamCtx, p)
	reader := p
	if p.ValidationMode == "blind" {
		reader, err = resolveReaderProfile(cfg, p)
		if err != nil {
			fail(err.Error())
			return
		}
	}
	auditor, err := resolveAuditProfile(cfg, p, "")
	if err != nil {
		fail(err.Error())
		return
	}
	dialect, err := composeDialect(req.Mode, req.Domains, req.Text)
	if err != nil {
		fail(err.Error())
		return
	}
	if fastResp, handled, fastErr := tryFastCompileStrategy(req, p, dialect); handled {
		fastResp.ElapsedMs = time.Since(startedAt).Milliseconds()
		if fastErr != nil {
			recordCompileAuditHistory(req, fastResp, fastErr)
			failResp(fastErr.Error(), fastResp)
			return
		}
		recordCompileSavings(fastResp)
		recordCompileAuditHistory(req, fastResp, nil)
		stream.emit("result", fastResp)
		return
	}
	var chunkPlan compileChunkPlan
	req, chunkPlan = newCompileChunkPlan(req, true)
	if (req.Verify || req.StrictGate) && chunkPlan.shouldChunk {
		if chunks := chunkPlan.selectChunks(); len(chunks) >= 2 {
			stream.emit("stage", map[string]any{"stage": "generating", "chunk_done": 0, "chunk_total": len(chunks)})
			out, err := compileChunkedValidated(streamCtx, req, p, auditor, reader, dialect, makeCacheKey(dialect, p, req.Text), chunks, chunkStreamHooks{
				onProgress: func(done, total int) {
					stream.emit("stage", map[string]any{"stage": "generating", "chunk_done": done, "chunk_total": total})
				},
				onOrderedChunk: func(chunk string) {
					stream.emit("delta", map[string]any{"chunk": chunk, "reset": false})
				},
				onFirstDelta: func(d string) {
					stream.emit("delta", map[string]any{"chunk": d, "reset": false})
				},
				onFirstReset: func() {
					stream.emit("delta", map[string]any{"chunk": "", "reset": true})
				},
				onAllGenerated: func() {
					stream.emit("stage", map[string]string{"stage": "validating"})
				},
			}, startedAt)
			if err != nil {
				var validationErr *ValidationError
				if errors.As(err, &validationErr) {
					out.Validation = validationErr.Validation
				}
				recordCompileAuditHistory(req, out, err)
				failResp(err.Error(), out)
				return
			}
			recordCompileSavings(out)
			recordCompileAuditHistory(req, out, nil)
			stream.emit("result", out)
			return
		}
	}

	// 生成缓存命中时不做流式（没有可流的内容），直接进入校验并给结果。
	cacheKey := makeCacheKey(dialect, p, req.Text)
	candidate := ""
	cacheHit := false
	if !req.NoCache {
		now := time.Now().Unix()
		cacheMutex.RLock()
		cached, hit := diskCache[cacheKey]
		cacheMutex.RUnlock()
		if hit && cached.Compiled != "" {
			if cached.Audit != "" || now-cached.LastAccess >= 30 {
				cacheMutex.Lock()
				if current, ok := diskCache[cacheKey]; ok && current.Compiled != "" && (current.Audit != "" || now-current.LastAccess >= 30) {
					current.LastAccess = now
					current.Audit = ""
					diskCache[cacheKey] = current
				}
				cacheMutex.Unlock()
			}
			if len(babelStructureIssues(req.Text, cached.Compiled)) == 0 {
				candidate = cached.Compiled
				cacheHit = true
			}
		}
	}
	var genErr error
	strategy := "llm_compile"
	if cacheHit {
		stream.emit("stage", map[string]string{"stage": "validating"})
	} else {
		candidate = ""
		if chunkPlan.shouldChunk {
			strategy = "llm_parallel"
			chunks := chunkPlan.selectChunks()
			if len(chunks) >= 2 {
				stream.emit("stage", map[string]any{"stage": "generating", "chunk_done": 0, "chunk_total": len(chunks)})
			} else {
				stream.emit("stage", map[string]string{"stage": "generating"})
			}
			candidate, genErr = runParallelChunkGenerationWithOptions(streamCtx, p, dialect, req.Text, chunks, true, req.NoCache, chunkStreamHooks{
				onProgress: func(done, total int) {
					stream.emit("stage", map[string]any{"stage": "generating", "chunk_done": done, "chunk_total": total})
				},
				onOrderedChunk: func(chunk string) {
					stream.emit("delta", map[string]any{"chunk": chunk, "reset": false})
				},
				onFirstDelta: func(d string) {
					stream.emit("delta", map[string]any{"chunk": d, "reset": false})
				},
				onFirstReset: func() {
					stream.emit("delta", map[string]any{"chunk": "", "reset": true})
				},
			})
			if genErr == nil && streamCtx.Err() == nil && len(babelStructureIssues(req.Text, candidate)) > 0 {
				stream.emit("delta", map[string]any{"chunk": "", "reset": true})
				stream.emit("stage", map[string]string{"stage": "rewriting"})
				candidate, genErr = enforceBabelStructureContract(streamCtx, p, dialect, req.Text, candidate, "")
				if genErr == nil && strings.TrimSpace(candidate) != "" {
					stream.emit("delta", map[string]any{"chunk": candidate, "reset": false})
				}
			}
		} else {
			stream.emit("stage", map[string]string{"stage": "generating"})
			candidate, genErr = generateBabelCandidateStream(streamCtx, p, dialect, req.Text, streamHooks{
				onStage: func(stage string) { stream.emit("stage", map[string]string{"stage": stage}) },
				onDelta: func(chunk string) { stream.emit("delta", map[string]any{"chunk": chunk, "reset": false}) },
				onReset: func() { stream.emit("delta", map[string]any{"chunk": "", "reset": true}) },
			})
		}
		if genErr == nil && streamCtx.Err() == nil && !req.NoCache && strings.TrimSpace(candidate) != "" {
			now := time.Now()
			cacheMutex.Lock()
			setDiskCacheEntryLocked(cacheKey, CacheEntry{Compiled: candidate, Model: p.Model, Mode: dialect.Name,
				CreatedAt: now.Format(time.RFC3339), LastAccess: now.Unix()})
			evictCacheIfNeededLocked()
			cacheMutex.Unlock()
			scheduleDiskCacheSave()
		}
	}

	out := CompileResp{Compiled: candidate, Dialect: dialect.Name, CacheHit: cacheHit, Strategy: strategy}
	if genErr == nil && streamCtx.Err() != nil {
		genErr = streamCtx.Err()
	}
	if genErr != nil {
		out.Validation = newValidation("error", "none", genErr.Error())
		var validationErr *ValidationError
		if errors.As(genErr, &validationErr) {
			out.Validation = validationErr.Validation
		}
		out.Audit = validationSummary(out.Validation)
		out.ElapsedMs = time.Since(startedAt).Milliseconds()
		_ = fillCompileStats(&out, req.Text, p.TokenEncoding)
		recordCompileAuditHistory(req, out, genErr)
		failResp(genErr.Error(), out)
		return
	}

	if !cacheHit {
		stream.emit("stage", map[string]string{"stage": "validating"})
	}
	out, err = validateAndFinalizeCompileResponse(streamCtx, req, p, auditor, reader, out, startedAt)
	if err != nil {
		var validationErr *ValidationError
		if errors.As(err, &validationErr) {
			out.Validation = validationErr.Validation
		}
		recordCompileAuditHistory(req, out, err)
		failResp(err.Error(), out)
		return
	}
	recordCompileSavings(out)
	recordCompileAuditHistory(req, out, nil)
	stream.emit("result", out)
}
