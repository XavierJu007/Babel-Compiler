package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func useChunkedValidation(req CompileReq) bool {
	return (req.Verify || req.StrictGate) && shouldCompileInChunks(req)
}

func validationMethodForMode(mode string) string {
	if normalizeValidationMode(mode) == "blind" {
		return "blind_read"
	}
	return "llm_compare"
}

type chunkOutcome struct {
	Source     string
	Candidate  string
	CacheHit   bool
	Adopted    bool
	GenErr     error
	Validation ValidationResult
	Note       string
}

func keywordsPresentIn(keywords []string, src string) []string {
	if len(keywords) == 0 {
		return nil
	}
	srcLower := strings.ToLower(src)
	var present []string
	for _, keyword := range keywords {
		kw := strings.TrimSpace(keyword)
		if kw != "" && strings.Contains(srcLower, strings.ToLower(kw)) {
			present = append(present, kw)
		}
	}
	return present
}

func runChunkedCompileValidated(ctx context.Context, req CompileReq, p, auditor, reader Profile, dialect Dialect, chunks []string, hooks chunkStreamHooks) ([]chunkOutcome, error) {
	outcomes := make([]chunkOutcome, len(chunks))
	ready := make([]bool, len(chunks))
	var emitMu sync.Mutex
	doneCount := 0
	nextEmit := 0
	firstStreamed := false
	var firstDeltaSent atomic.Bool
	emittedAny := false

	workers := parallelChunkWorkers
	if workers > len(chunks) {
		workers = len(chunks)
	}
	englishOnly := isEnglishOnlySource(req.Text)
	autoStrategy := normalizeCompileStrategy(req.Strategy) == "auto"

	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for {
				idx := int(next.Add(1) - 1)
				if idx >= len(chunks) {
					return
				}
				if ctx.Err() != nil {
					return
				}
				src := chunks[idx]
				outcomes[idx].Source = src

				var live *streamHooks
				if idx == 0 && hooks.onFirstDelta != nil {
					live = &streamHooks{
						onDelta: func(d string) {
							firstDeltaSent.Store(true)
							hooks.onFirstDelta(d)
						},
						onReset: func() {
							firstDeltaSent.Store(false)
							if hooks.onFirstReset != nil {
								hooks.onFirstReset()
							}
						},
					}
				}
				tChunkGen := time.Now()
				cand, cacheHit, genErr := generateChunk(ctx, p, dialect, chunks, idx, englishOnly, true, req.NoCache, live)
				if !cacheHit {
					isFallbackCall := modelCallMetaFromContext(ctx).purpose == "fallback_compile"
					chunkErrDetail := ""
					if genErr != nil {
						chunkErrDetail = genErr.Error()
					}
					recordRequestLLMCompileObservation(ctx, time.Since(tChunkGen), isFallbackCall, effectiveCompilerProfile(p).Model, genErr == nil && strings.TrimSpace(cand) != "", chunkErrDetail)
				}
				if genErr != nil {
					if ctx.Err() != nil {
						return
					}
					outcomes[idx].GenErr = genErr
					outcomes[idx].Note = "生成失败: " + genErr.Error()
				} else {
					outcomes[idx].Candidate = cand
					outcomes[idx].CacheHit = cacheHit
				}

				emitMu.Lock()
				doneCount++
				if idx == 0 && genErr == nil {
					firstStreamed = !cacheHit
					if firstStreamed {
						emittedAny = true
					}
				}
				if idx == 0 && genErr != nil && firstDeltaSent.Load() {
					firstDeltaSent.Store(false)
					if hooks.onFirstReset != nil {
						hooks.onFirstReset()
					}
				}
				if hooks.onProgress != nil {
					hooks.onProgress(doneCount, len(chunks))
				}
				if hooks.onOrderedChunk != nil {
					ready[idx] = true
					for nextEmit < len(chunks) && ready[nextEmit] {
						if outcomes[nextEmit].GenErr == nil && !(nextEmit == 0 && firstStreamed) {
							seg := outcomes[nextEmit].Candidate
							if emittedAny {
								seg = "\n" + seg
							}
							emittedAny = true
							hooks.onOrderedChunk(seg)
						}
						nextEmit++
					}
				}
				if doneCount == len(chunks) && hooks.onAllGenerated != nil {
					hooks.onAllGenerated()
				}
				emitMu.Unlock()

				if genErr != nil {
					continue
				}

				if autoStrategy || req.SkipAuditIfNotShorter {
					srcMeasure, err := measureTokens(src, p.TokenEncoding)
					if err != nil {
						outcomes[idx].Validation = newValidation("error", "none", err.Error())
						outcomes[idx].Note = "校验error: " + err.Error()
						continue
					}
					candMeasure, err := measureTokens(cand, p.TokenEncoding)
					if err != nil {
						outcomes[idx].Validation = newValidation("error", "none", err.Error())
						outcomes[idx].Note = "校验error: " + err.Error()
						continue
					}
					if candMeasure.Tokens >= srcMeasure.Tokens {
						outcomes[idx].Validation = newValidation("not_run", "none")
						outcomes[idx].Note = "未缩短"
						continue
					}
				}

				kw := keywordsPresentIn(req.RequiredKeywords, src)
				cacheable := req.proxyPath && proxyValidationCacheTTL > 0
				var vkey validationCacheKey
				var v ValidationResult
				fromCache := false
				if cacheable {
					vkey = makeValidationCacheKey(CompileReq{Text: src, RequiredKeywords: kw}, p.ValidationMode, auditor, reader, cand)
					if cached, ok := validationCache.Get(vkey); ok {
						v = cloneValidationResult(cached)
						fromCache = true
						recordRequestValidationReused(ctx, v.Method)
					} else if proxyNegativeCacheTTL > 0 && negativeCache.Get(validationRejectMemoKey(vkey)) {
						v = newValidation("failed", validationMethodForMode(p.ValidationMode), "近期同一候选已被同一校验配置拒绝")
						fromCache = true
						recordRequestValidationRejectionReused(ctx, validationStageMethodName(p.ValidationMode), v.Issues)
					}
				}
				if !fromCache {
					release, acquired, canceled := chunkCompileSem.Acquire(ctx, proxyCompileQueueTimeout)
					if canceled {
						return
					}
					if !acquired {
						outcomes[idx].Validation = newValidation("error", "none", "编译并发队列繁忙")
						outcomes[idx].Note = "校验error: 编译并发队列繁忙"
						continue
					}
					tChunkVal := time.Now()
					if p.ValidationMode == "blind" {
						v = runBlindValidationContext(ctx, reader, auditor, src, cand, kw)
					} else {
						v = runValidationContext(ctx, auditor, src, cand, kw)
					}
					chunkValObs := "failed"
					if v.Status == "passed" {
						chunkValObs = "passed"
					}
					recordRequestValidationObservation(ctx, validationStageMethodForResult(v.Method, p.ValidationMode), chunkValObs, time.Since(tChunkVal), v.Issues)
					release()
					if ctx.Err() != nil {
						return
					}
					if cacheable {
						if v.Status == "passed" {
							validationCache.Put(vkey, cloneValidationResult(v), proxyValidationCacheTTL)
							scheduleValidationCacheSave()
						} else if v.Status == "failed" && proxyNegativeCacheTTL > 0 {
							negativeCache.Put(validationRejectMemoKey(vkey), proxyNegativeCacheTTL)
						}
					}
				}

				outcomes[idx].Validation = v
				if req.AutoRepairLiterals && ctx.Err() == nil && v.Status == "failed" {
					repairIssues := literalRepairIssues(v, fromCache, src, cand, kw)
					if len(repairIssues) > 0 {
						relGen, acqGen, canGen := chunkCompileSem.Acquire(ctx, proxyCompileQueueTimeout)
						if canGen {
							return
						}
						if acqGen {
							tChunkRepair := time.Now()
							repaired, repErr := repairLiteralInvariants(ctx, p, dialect, src, cand, repairIssues)
							relGen()
							if repErr == nil && strings.TrimSpace(repaired) != "" && ctx.Err() == nil {
								recordRequestLiteralRepairObservation(ctx, time.Since(tChunkRepair), true, "自动字面量修复已应用")
								srcMeasure, sErr := measureTokens(src, p.TokenEncoding)
								repMeasure, rErr := measureTokens(repaired, p.TokenEncoding)
								if sErr == nil && rErr == nil && repMeasure.Tokens < srcMeasure.Tokens &&
									len(checkDeterministicInvariants(src, repaired, kw)) == 0 &&
									len(babelStructureIssues(src, repaired)) == 0 {
									var repV ValidationResult
									repFromCache := false
									var repVKey validationCacheKey
									if cacheable {
										repVKey = makeValidationCacheKey(CompileReq{Text: src, RequiredKeywords: kw}, p.ValidationMode, auditor, reader, repaired)
										if cached, ok := validationCache.Get(repVKey); ok {
											repV = cloneValidationResult(cached)
											repFromCache = true
										} else if proxyNegativeCacheTTL > 0 && negativeCache.Get(validationRejectMemoKey(repVKey)) {
											repV = newValidation("failed", validationMethodForMode(p.ValidationMode), "近期同一修复候选已被同一校验配置拒绝")
											repFromCache = true
										}
									}
									if !repFromCache {
										relAud, acqAud, canAud := chunkCompileSem.Acquire(ctx, proxyCompileQueueTimeout)
										if canAud {
											return
										}
										if acqAud {
											tRepChunkVal := time.Now()
											if p.ValidationMode == "blind" {
												repV = runBlindValidationContext(ctx, reader, auditor, src, repaired, kw)
											} else {
												repV = runValidationContext(ctx, auditor, src, repaired, kw)
											}
											repChunkValObs := "failed"
											if repV.Status == "passed" {
												repChunkValObs = "passed"
											}
											recordRequestValidationObservation(ctx, validationStageMethodForResult(repV.Method, p.ValidationMode), repChunkValObs, time.Since(tRepChunkVal), repV.Issues)
											relAud()
											if ctx.Err() != nil {
												return
											}
											if cacheable {
												if repV.Status == "passed" {
													validationCache.Put(repVKey, cloneValidationResult(repV), proxyValidationCacheTTL)
													scheduleValidationCacheSave()
												} else if repV.Status == "failed" && proxyNegativeCacheTTL > 0 {
													negativeCache.Put(validationRejectMemoKey(repVKey), proxyNegativeCacheTTL)
												}
											}
										}
									} else if repV.Status == "passed" {
										recordRequestValidationReused(ctx, repV.Method)
									} else if repV.Status == "failed" {
										recordRequestValidationRejectionReused(ctx, validationStageMethodName(p.ValidationMode), repV.Issues)
									}
									if repV.Status == "passed" {
										recordRequestValidationRepaired(ctx, validationStageMethodForResult(repV.Method, p.ValidationMode), repFromCache, "复用已校验缓存（修复后）")
										proxyMetrics.literalRepairSuccessTotal.Add(1)
										cand = repaired
										outcomes[idx].Candidate = repaired
										v = repV
										outcomes[idx].Validation = repV
										if !req.NoCache {
											_, chunkKey := chunkPromptHintAndKey(dialect, p, chunks, idx, englishOnly, true)
											if chunkKey != "" {
												now := time.Now()
												cacheMutex.Lock()
												setDiskCacheEntryLocked(chunkKey, CacheEntry{
													Compiled:   repaired,
													Model:      p.Model,
													Mode:       dialect.Name,
													CreatedAt:  now.Format(time.RFC3339),
													LastAccess: now.Unix(),
												})
												evictCacheIfNeededLocked()
												cacheMutex.Unlock()
												scheduleDiskCacheSave()
											}
										}
									}
								}
							}
						}
					}
				}
				outcomes[idx].Adopted = v.Status == "passed"
				if !outcomes[idx].Adopted {
					issue := v.Status
					if len(v.Issues) > 0 {
						issue = v.Issues[0]
					}
					outcomes[idx].Note = "校验" + v.Status + ": " + issue
				}
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return outcomes, nil
}

func compileChunkedValidated(ctx context.Context, req CompileReq, p, auditor, reader Profile, dialect Dialect, cacheKey string, chunks []string, hooks chunkStreamHooks, startedAt time.Time) (CompileResp, error) {
	releaseProxy := func() {}
	if req.proxyPath {
		release, acquired, canceled := proxyCompileSem.Acquire(ctx, proxyCompileQueueTimeout)
		if canceled {
			return CompileResp{
				Dialect:   dialect.Name,
				Strategy:  "llm_parallel",
				ElapsedMs: time.Since(startedAt).Milliseconds(),
			}, ctx.Err()
		}
		if !acquired {
			return CompileResp{
				Dialect:   dialect.Name,
				Strategy:  "llm_parallel",
				ElapsedMs: time.Since(startedAt).Milliseconds(),
			}, errProxyCompileQueueTimeout
		}
		var releaseOnce sync.Once
		releaseProxy = func() { releaseOnce.Do(release) }
		defer releaseProxy()
	}

	outcomes, err := runChunkedCompileValidated(ctx, req, p, auditor, reader, dialect, chunks, hooks)
	if err != nil {
		return CompileResp{
			Dialect:   dialect.Name,
			Strategy:  "llm_parallel",
			ElapsedMs: time.Since(startedAt).Milliseconds(),
		}, err
	}

	allGenerated := true
	allCacheHit := true
	candidates := make([]string, len(outcomes))
	for i, o := range outcomes {
		if o.GenErr != nil {
			allGenerated = false
		} else {
			candidates[i] = o.Candidate
		}
		if !o.CacheHit {
			allCacheHit = false
		}
	}
	rawJoined := ""
	if allGenerated {
		rawJoined = strings.Join(candidates, "\n")
	}

	if allGenerated && len(babelStructureIssues(req.Text, rawJoined)) > 0 {
		rewritten := ""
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
					rewritten = cached.Compiled
					cacheHit = true
				}
			}
		}
		if !cacheHit {
			var genErr error
			rewritten, genErr = enforceBabelStructureContract(ctx, p, dialect, req.Text, rawJoined, "")
			if genErr != nil {
				out := CompileResp{Compiled: rewritten, Dialect: dialect.Name, Strategy: "llm_parallel"}
				out.Validation = newValidation("error", "none", genErr.Error())
				var validationErr *ValidationError
				if errors.As(genErr, &validationErr) {
					out.Validation = validationErr.Validation
				}
				out.Audit = validationSummary(out.Validation)
				_ = fillCompileStats(&out, req.Text, p.TokenEncoding)
				out.ElapsedMs = time.Since(startedAt).Milliseconds()
				return out, genErr
			}
			if !req.NoCache && strings.TrimSpace(rewritten) != "" {
				now := time.Now()
				cacheMutex.Lock()
				setDiskCacheEntryLocked(cacheKey, CacheEntry{
					Compiled:   rewritten,
					Model:      p.Model,
					Mode:       dialect.Name,
					CreatedAt:  now.Format(time.RFC3339),
					LastAccess: now.Unix(),
				})
				evictCacheIfNeededLocked()
				cacheMutex.Unlock()
				scheduleDiskCacheSave()
			}
		}
		releaseProxy()
		return validateAndFinalizeCompileResponse(ctx, req, p, auditor, reader, CompileResp{
			Compiled: rewritten,
			Dialect:  dialect.Name,
			Strategy: "llm_parallel",
			CacheHit: cacheHit,
		}, startedAt)
	}

	method := validationMethodForMode(p.ValidationMode)

	adopted := 0
	parts := make([]string, len(outcomes))
	var fallbackNotes []string
	for i, o := range outcomes {
		if o.Adopted {
			adopted++
			parts[i] = o.Candidate
		} else {
			if i < len(outcomes)-1 {
				// Preserve blank-line (\n\n) boundaries between blocks when joining with "\n".
				parts[i] = strings.TrimSuffix(strings.TrimSuffix(o.Source, "\n"), "\r")
			} else {
				parts[i] = strings.TrimRight(o.Source, "\r\n")
			}
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("第%d块 %s", i+1, o.Note))
		}
	}
	final := strings.Join(parts, "\n")

	if adopted == 0 {
		hasFailed := false
		hasError := false
		allGenFailed := true
		firstGenFailIdx := -1
		var issues []string
		for i, o := range outcomes {
			if o.GenErr == nil {
				allGenFailed = false
			} else if firstGenFailIdx < 0 {
				firstGenFailIdx = i
			}
			switch {
			case o.GenErr != nil:
				hasError = true
				issues = append(issues, fmt.Sprintf("第%d块: %s", i+1, o.GenErr.Error()))
			case o.Validation.Status == "failed":
				hasFailed = true
				if len(o.Validation.Issues) > 0 {
					for _, iss := range o.Validation.Issues {
						issues = append(issues, fmt.Sprintf("第%d块: %s", i+1, iss))
					}
				} else {
					issues = append(issues, fmt.Sprintf("第%d块: 校验未通过", i+1))
				}
			case o.Validation.Status == "error":
				hasError = true
				if len(o.Validation.Issues) > 0 {
					for _, iss := range o.Validation.Issues {
						issues = append(issues, fmt.Sprintf("第%d块: %s", i+1, iss))
					}
				} else {
					issues = append(issues, fmt.Sprintf("第%d块: 校验异常", i+1))
				}
			}
		}

		if allGenFailed && firstGenFailIdx >= 0 {
			return CompileResp{
				Dialect:   dialect.Name,
				Strategy:  "llm_parallel",
				ElapsedMs: time.Since(startedAt).Milliseconds(),
			}, fmt.Errorf("第 %d 块编译失败: %w", firstGenFailIdx+1, outcomes[firstGenFailIdx].GenErr)
		}

		if !hasFailed && !hasError {
			out := CompileResp{
				Compiled: rawJoined,
				Dialect:  dialect.Name,
				Strategy: "llm_parallel",
				CacheHit: allCacheHit,
			}
			if err := fillCompileStats(&out, req.Text, p.TokenEncoding); err != nil {
				out.ElapsedMs = time.Since(startedAt).Milliseconds()
				return out, err
			}
			out = autoFallbackCompileResp(req, p, out)
			out.ElapsedMs = time.Since(startedAt).Milliseconds()
			return out, nil
		}

		status := "error"
		if hasFailed {
			status = "failed"
		}
		out := CompileResp{
			Compiled: rawJoined,
			Dialect:  dialect.Name,
			Strategy: "llm_parallel",
			CacheHit: allCacheHit && allGenerated,
		}
		_ = fillCompileStats(&out, req.Text, p.TokenEncoding)
		out.Validation = newValidation(status, method, issues...)
		if p.ValidationMode == "blind" {
			out.Validation.PolicyVersion = blindValidationPolicyVersion
		}
		out.Audit = validationSummary(out.Validation)
		out.ElapsedMs = time.Since(startedAt).Milliseconds()
		if req.StrictGate {
			return out, &ValidationError{Validation: out.Validation}
		}
		return out, nil
	}

	out := CompileResp{
		Compiled: final,
		Dialect:  dialect.Name,
		Strategy: "llm_parallel",
		CacheHit: allCacheHit,
	}
	var kwIssues []string
	if len(req.RequiredKeywords) > 0 {
		finalLower := strings.ToLower(final)
		for _, keyword := range req.RequiredKeywords {
			kw := strings.TrimSpace(keyword)
			if kw != "" && !strings.Contains(finalLower, strings.ToLower(kw)) {
				kwIssues = append(kwIssues, fmt.Sprintf("缺失协议保留词: %s", kw))
			}
		}
	}
	if len(kwIssues) > 0 {
		out.Validation = newValidation("failed", "local_checks", kwIssues...)
		_ = fillCompileStats(&out, req.Text, p.TokenEncoding)
		out.Audit = validationSummary(out.Validation)
		out.ElapsedMs = time.Since(startedAt).Milliseconds()
		if req.StrictGate {
			return out, &ValidationError{Validation: out.Validation}
		}
		return out, nil
	}

	out.Validation = newValidation("passed", method)
	if p.ValidationMode == "blind" {
		out.Validation.PolicyVersion = blindValidationPolicyVersion
	}
	if allGenerated && adopted == len(outcomes) && !req.NoCache && strings.TrimSpace(rawJoined) != "" &&
		len(babelStructureIssues(req.Text, rawJoined)) == 0 {
		now := time.Now()
		cacheMutex.Lock()
		setDiskCacheEntryLocked(cacheKey, CacheEntry{
			Compiled:   rawJoined,
			Model:      p.Model,
			Mode:       dialect.Name,
			CreatedAt:  now.Format(time.RFC3339),
			LastAccess: now.Unix(),
		})
		evictCacheIfNeededLocked()
		cacheMutex.Unlock()
		scheduleDiskCacheSave()
	}
	if req.proxyPath && proxyValidationCacheTTL > 0 && adopted == len(outcomes) {
		validationCache.Put(makeValidationCacheKey(req, p.ValidationMode, auditor, reader, rawJoined), cloneValidationResult(out.Validation), proxyValidationCacheTTL)
		scheduleValidationCacheSave()
	}
	if adopted < len(outcomes) {
		out.Reason = fmt.Sprintf("分块校验：%d 块中 %d 块通过并采用压缩结果，%d 块保留原文（%s）",
			len(outcomes), adopted, len(outcomes)-adopted, strings.Join(fallbackNotes, "；"))
	}
	if err := fillCompileStats(&out, req.Text, p.TokenEncoding); err != nil {
		out.ElapsedMs = time.Since(startedAt).Milliseconds()
		return out, err
	}
	if normalizeCompileStrategy(req.Strategy) == "auto" &&
		out.Stats.OriginalTokens > 0 && out.Stats.CompiledTokens >= out.Stats.OriginalTokens {
		out = autoFallbackCompileResp(req, p, out)
	}
	out.Audit = validationSummary(out.Validation)
	out.ElapsedMs = time.Since(startedAt).Milliseconds()
	return out, nil
}
