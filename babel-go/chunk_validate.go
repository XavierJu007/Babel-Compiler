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

func chunkRejectMemoKey(chunkKey, validationMode string, auditor, reader Profile, requiredKeywords []string, autoRepair bool) string {
	mode := normalizeValidationMode(validationMode)
	var b strings.Builder
	b.WriteString("chunkreject\x00")
	b.WriteString(chunkKey)
	b.WriteByte(0)
	b.WriteString(mode)
	b.WriteByte(0)
	b.WriteString(sanitizeEndpointForCacheKey(compilerRequestURL(auditor.BaseURL)))
	b.WriteByte(0)
	b.WriteString(auditor.Model)
	if mode == "blind" {
		b.WriteByte(0)
		b.WriteString(sanitizeEndpointForCacheKey(compilerRequestURL(reader.BaseURL)))
		b.WriteByte(0)
		b.WriteString(reader.Model)
	}
	if len(requiredKeywords) > 0 {
		b.WriteByte(0)
		b.WriteString(strings.Join(requiredKeywords, "\x1f"))
	}
	if autoRepair {
		b.WriteString("\x00repair=1")
	} else {
		b.WriteString("\x00repair=0")
	}
	return "chunkreject\x00" + sha256Hex(b.String())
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
				kw := keywordsPresentIn(req.RequiredKeywords, src)
				cacheable := req.proxyPath && proxyValidationCacheTTL > 0
				_, chunkKey := chunkPromptHintAndKey(dialect, p, chunks, idx, englishOnly, true)

				// Proxy-only negative memo short-circuit: avoid repeatedly regenerating & re-auditing
				// a chunk that was just rejected under the exact same validation config, without ever
				// storing the rejected candidate in diskCache[chunkKey].
				if !req.NoCache && cacheable && proxyNegativeCacheTTL > 0 && chunkKey != "" &&
					negativeCache.Get(chunkRejectMemoKey(chunkKey, p.ValidationMode, auditor, reader, kw, req.AutoRepairLiterals)) {
					v := newValidation("failed", validationMethodForMode(p.ValidationMode), "近期同一候选已被同一校验配置拒绝")
					recordRequestValidationRejectionReused(ctx, validationStageMethodName(p.ValidationMode), v.Issues)
					outcomes[idx].Validation = v
					outcomes[idx].Adopted = false
					outcomes[idx].Note = "校验failed: " + v.Issues[0]
					emitMu.Lock()
					doneCount++
					if hooks.onProgress != nil {
						hooks.onProgress(doneCount, len(chunks))
					}
					if hooks.onOrderedChunk != nil {
						ready[idx] = true
						for nextEmit < len(chunks) && ready[nextEmit] {
							if outcomes[nextEmit].GenErr == nil && outcomes[nextEmit].Candidate != "" && !(nextEmit == 0 && firstStreamed) {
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
					continue
				}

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
						if !req.NoCache && cacheHit {
							_, chunkKey := chunkPromptHintAndKey(dialect, p, chunks, idx, englishOnly, true)
							deleteDiskCacheEntryIfMatch(chunkKey, cand)
						}
						outcomes[idx].Validation = newValidation("not_run", "none")
						outcomes[idx].Note = "未缩短"
						continue
					}
				}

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
				valBudgetShortCircuited := false
				if !fromCache {
					valMargin := estimateDynamicStageBudget(false, true)
					if valMargin < minValidationRemainingBudget {
						valMargin = minValidationRemainingBudget
					}
					if !hasSufficientRemainingBudget(ctx, valMargin) {
						perfMetrics.dynamicBudgetShortCircuitsTotal.Add(1)
						valBudgetShortCircuited = true
						v = newValidation("failed", validationMethodForMode(p.ValidationMode), "编译剩余时间预算不足，跳过远程校验并回退原文")
						recordRequestValidationObservation(ctx, validationStageMethodForResult(v.Method, p.ValidationMode), "failed", 0, v.Issues)
					} else {
						release, acquired, canceled := chunkCompileSem.Acquire(ctx, proxyCompileQueueTimeout)
						if canceled {
							return
						}
						if !acquired {
							outcomes[idx].Validation = newValidation("error", "none", "编译并发队列繁忙")
							outcomes[idx].Note = "校验error: 编译并发队列繁忙"
							continue
						}
						if !hasSufficientRemainingBudget(ctx, valMargin) {
							release()
							perfMetrics.dynamicBudgetShortCircuitsTotal.Add(1)
							valBudgetShortCircuited = true
							v = newValidation("failed", validationMethodForMode(p.ValidationMode), "编译剩余时间预算不足，跳过远程校验并回退原文")
							recordRequestValidationObservation(ctx, validationStageMethodForResult(v.Method, p.ValidationMode), "failed", 0, v.Issues)
						} else {
							tChunkVal := time.Now()
							if p.ValidationMode == "blind" {
								v = runBlindValidationContext(ctx, reader, auditor, src, cand, kw)
							} else {
								v = runValidationContext(ctx, auditor, src, cand, kw)
							}
							chunkValDur := time.Since(tChunkVal)
							perfMetrics.validatorLatency.Record(chunkValDur.Milliseconds())
							chunkValObs := "failed"
							if v.Status == "passed" {
								chunkValObs = "passed"
							}
							recordRequestValidationObservation(ctx, validationStageMethodForResult(v.Method, p.ValidationMode), chunkValObs, chunkValDur, v.Issues)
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
					}
				}

				outcomes[idx].Validation = v
				repairBudgetShortCircuited := false
				if req.AutoRepairLiterals && !valBudgetShortCircuited && ctx.Err() == nil && v.Status == "failed" &&
					!(cacheable && proxyNegativeCacheTTL > 0 && negativeCache.Get(repairRejectMemoKey(vkey, p))) {
					repairIssues := literalRepairIssues(v, fromCache, src, cand, kw)
					if len(repairIssues) > 0 {
						repairMargin := estimateDynamicStageBudget(true, false)
						if repairMargin < minValidationRemainingBudget {
							repairMargin = minValidationRemainingBudget
						}
						if !hasSufficientRemainingBudget(ctx, repairMargin) {
							perfMetrics.dynamicBudgetShortCircuitsTotal.Add(1)
							repairBudgetShortCircuited = true
							recordRequestLiteralRepairObservation(ctx, 0, false, "编译剩余时间预算不足，跳过自动字面量修复")
						} else {
							relGen, acqGen, canGen := chunkCompileSem.Acquire(ctx, proxyCompileQueueTimeout)
							if canGen {
								return
							}
							if acqGen {
								if !hasSufficientRemainingBudget(ctx, repairMargin) {
									relGen()
									perfMetrics.dynamicBudgetShortCircuitsTotal.Add(1)
									repairBudgetShortCircuited = true
									recordRequestLiteralRepairObservation(ctx, 0, false, "编译剩余时间预算不足，跳过自动字面量修复")
								} else {
									tChunkRepair := time.Now()
									repaired, repErr := repairLiteralInvariants(ctx, p, dialect, src, cand, repairIssues)
									repairDur := time.Since(tChunkRepair)
									relGen()
									if ctx.Err() == nil {
										if repErr != nil {
											recordRequestLiteralRepairObservation(ctx, repairDur, false, "自动字面量修复失败: "+repErr.Error())
										} else if strings.TrimSpace(repaired) == "" {
											recordRequestLiteralRepairObservation(ctx, repairDur, false, "自动字面量修复返回空结果")
											if cacheable && proxyNegativeCacheTTL > 0 {
												negativeCache.Put(repairRejectMemoKey(vkey, p), proxyNegativeCacheTTL)
											}
										} else {
											srcMeasure, sErr := measureTokens(src, p.TokenEncoding)
											repMeasure, rErr := measureTokens(repaired, p.TokenEncoding)
											switch {
											case sErr != nil || rErr != nil:
												recordRequestLiteralRepairObservation(ctx, repairDur, false, "自动字面量修复后 Token 计数不可用，已放弃")
											case repMeasure.Tokens >= srcMeasure.Tokens:
												recordRequestLiteralRepairObservation(ctx, repairDur, false, "自动字面量修复后未缩短，已放弃")
												if cacheable && proxyNegativeCacheTTL > 0 {
													negativeCache.Put(repairRejectMemoKey(vkey, p), proxyNegativeCacheTTL)
												}
											case len(checkDeterministicInvariants(src, repaired, kw)) > 0 ||
												len(babelStructureIssues(src, repaired)) > 0:
												recordRequestLiteralRepairObservation(ctx, repairDur, false, "自动字面量修复后仍未通过本地不变量或结构检查")
												if cacheable && proxyNegativeCacheTTL > 0 {
													negativeCache.Put(repairRejectMemoKey(vkey, p), proxyNegativeCacheTTL)
												}
											default:
												var repV ValidationResult
												repFromCache := false
												repBudgetSkipped := false
												var repValDur time.Duration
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
													if !hasSufficientRemainingBudget(ctx, minValidationRemainingBudget) {
														perfMetrics.dynamicBudgetShortCircuitsTotal.Add(1)
														repBudgetSkipped = true
														repV = newValidation("failed", validationMethodForMode(p.ValidationMode), "编译剩余时间预算不足，跳过修复后二次校验并回退原文")
													} else {
														relAud, acqAud, canAud := chunkCompileSem.Acquire(ctx, proxyCompileQueueTimeout)
														if canAud {
															return
														}
														if acqAud {
															if !hasSufficientRemainingBudget(ctx, minValidationRemainingBudget) {
																relAud()
																perfMetrics.dynamicBudgetShortCircuitsTotal.Add(1)
																repBudgetSkipped = true
																repV = newValidation("failed", validationMethodForMode(p.ValidationMode), "编译剩余时间预算不足，跳过修复后二次校验并回退原文")
															} else {
																tRepChunkVal := time.Now()
																if p.ValidationMode == "blind" {
																	repV = runBlindValidationContext(ctx, reader, auditor, src, repaired, kw)
																} else {
																	repV = runValidationContext(ctx, auditor, src, repaired, kw)
																}
																repValDur = time.Since(tRepChunkVal)
																perfMetrics.validatorLatency.Record(repValDur.Milliseconds())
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
														}
													}
												}
												if repV.Status == "passed" {
													recordRequestLiteralRepairObservation(ctx, repairDur, true, "自动字面量修复已应用")
													if !repFromCache {
														recordRequestValidationObservation(ctx, validationStageMethodForResult(repV.Method, p.ValidationMode), "passed", repValDur, repV.Issues)
													} else {
														recordRequestValidationReused(ctx, repV.Method)
													}
													recordRequestValidationRepaired(ctx, validationStageMethodForResult(repV.Method, p.ValidationMode), repFromCache, "复用已校验缓存（修复后）")
													proxyMetrics.literalRepairSuccessTotal.Add(1)
													cand = repaired
													outcomes[idx].Candidate = repaired
													v = repV
													outcomes[idx].Validation = repV
												} else {
													failDetail := "自动字面量修复后未通过二次校验"
													if repBudgetSkipped {
														repairBudgetShortCircuited = true
														failDetail = "自动字面量修复后剩余时间预算不足，已放弃"
													} else if repV.Status == "error" || repV.Status == "" {
														failDetail = "自动字面量修复后二次校验服务异常"
													}
													recordRequestLiteralRepairObservation(ctx, repairDur, false, failDetail)
													if !repFromCache && repV.Status != "" {
														recordRequestValidationObservation(ctx, validationStageMethodForResult(repV.Method, p.ValidationMode), "failed", repValDur, repV.Issues)
													} else if repFromCache && repV.Status == "failed" {
														recordRequestValidationRejectionReused(ctx, validationStageMethodName(p.ValidationMode), repV.Issues)
													}
													if cacheable && proxyNegativeCacheTTL > 0 && repV.Status == "failed" && !repBudgetSkipped {
														negativeCache.Put(repairRejectMemoKey(vkey, p), proxyNegativeCacheTTL)
													}
												}
											}
										}
									}
								}
							}
						}
					}
				}
				outcomes[idx].Adopted = v.Status == "passed"
				if outcomes[idx].Adopted {
					if !req.NoCache {
						if chunkShrinks(src, cand, p.TokenEncoding) && len(checkLiteralRetention(src, cand, kw)) == 0 {
							cacheChunkCandidate(dialect, p, chunks, idx, englishOnly, true, cand)
						} else if cacheHit {
							_, chunkKey := chunkPromptHintAndKey(dialect, p, chunks, idx, englishOnly, true)
							deleteDiskCacheEntryIfMatch(chunkKey, cand)
						}
					}
				} else {
					if !req.NoCache && cacheHit && v.Status == "failed" {
						deleteDiskCacheEntryIfMatch(chunkKey, cand)
					}
					if !req.NoCache && cacheable && proxyNegativeCacheTTL > 0 && chunkKey != "" &&
						v.Status == "failed" && !valBudgetShortCircuited && !repairBudgetShortCircuited {
						negativeCache.Put(chunkRejectMemoKey(chunkKey, p.ValidationMode, auditor, reader, kw, false), proxyNegativeCacheTTL)
						if req.AutoRepairLiterals {
							negativeCache.Put(chunkRejectMemoKey(chunkKey, p.ValidationMode, auditor, reader, kw, true), proxyNegativeCacheTTL)
						}
					}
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

func countMarkdownFenceLines(text string) int {
	count := 0
	pos := 0
	for pos <= len(text) {
		nl := strings.IndexByte(text[pos:], '\n')
		end := len(text)
		if nl >= 0 {
			end = pos + nl
		}
		line := strings.TrimSpace(strings.TrimRight(text[pos:end], "\r"))
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			count++
		}
		if nl < 0 {
			break
		}
		pos = end + 1
	}
	return count
}

// checkLiteralRetention performs a lightweight whole-document literal and deterministic
// invariant check on stitched multi-chunk output to ensure stitching never breaks an invariant.
func checkLiteralRetention(orig, stitched string, requiredKeywords []string) []string {
	issues := checkDeterministicInvariants(orig, stitched, requiredKeywords)
	if countMarkdownFenceLines(orig)%2 == 0 && countMarkdownFenceLines(stitched)%2 != 0 {
		issues = append(issues, "分块拼接结果存在未闭合代码围栏")
	}
	return issues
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

	totalChunks := len(outcomes)
	allGenerated := true
	allCacheHit := true
	adopted := 0
	candidates := make([]string, totalChunks)
	parts := make([]string, totalChunks)
	var fallbackNotes []string
	for i, o := range outcomes {
		if o.GenErr != nil {
			allGenerated = false
		} else {
			candidates[i] = o.Candidate
		}
		if !o.CacheHit {
			allCacheHit = false
		}
		if o.Adopted {
			adopted++
			parts[i] = o.Candidate
		} else {
			parts[i] = trimChunkSourceForStitch(o.Source, i == totalChunks-1)
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("第%d块 %s", i+1, o.Note))
		}
	}
	rawJoined := ""
	if allGenerated {
		rawJoined = strings.Join(candidates, "\n")
	}

	// Only run whole-document structure rewrite when EVERY chunk was generated and adopted;
	// partial adoption stitches adopted chunks with verbatim fallback chunks (which naturally
	// retain source headings) and must never discard passing chunks to chase a whole-doc rewrite.
	if allGenerated && adopted == totalChunks && len(babelStructureIssues(req.Text, rawJoined)) > 0 {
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
				out := CompileResp{
					Compiled:       rewritten,
					Dialect:        dialect.Name,
					Strategy:       "llm_parallel",
					AdoptedChunks:  0,
					FallbackChunks: totalChunks,
					TotalChunks:    totalChunks,
				}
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
			Compiled:       rewritten,
			Dialect:        dialect.Name,
			Strategy:       "llm_parallel",
			CacheHit:       cacheHit,
			AdoptedChunks:  totalChunks,
			FallbackChunks: 0,
			TotalChunks:    totalChunks,
		}, startedAt)
	}

	method := validationMethodForMode(p.ValidationMode)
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
				Dialect:        dialect.Name,
				Strategy:       "llm_parallel",
				ElapsedMs:      time.Since(startedAt).Milliseconds(),
				AdoptedChunks:  0,
				FallbackChunks: totalChunks,
				TotalChunks:    totalChunks,
			}, fmt.Errorf("第 %d 块编译失败: %w", firstGenFailIdx+1, outcomes[firstGenFailIdx].GenErr)
		}

		if !hasFailed && !hasError {
			out := CompileResp{
				Compiled:       rawJoined,
				Dialect:        dialect.Name,
				Strategy:       "llm_parallel",
				CacheHit:       allCacheHit,
				AdoptedChunks:  0,
				FallbackChunks: totalChunks,
				TotalChunks:    totalChunks,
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
		compiledOut := rawJoined
		strategy := "llm_parallel"
		if !allGenerated || strings.TrimSpace(compiledOut) == "" {
			compiledOut = req.Text
			strategy = "passthrough"
		}
		out := CompileResp{
			Compiled:       compiledOut,
			Dialect:        dialect.Name,
			Strategy:       strategy,
			CacheHit:       allCacheHit && allGenerated,
			AdoptedChunks:  0,
			FallbackChunks: totalChunks,
			TotalChunks:    totalChunks,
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
		Compiled:       final,
		Dialect:        dialect.Name,
		Strategy:       "llm_parallel",
		CacheHit:       allCacheHit,
		AdoptedChunks:  adopted,
		FallbackChunks: totalChunks - adopted,
		TotalChunks:    totalChunks,
	}

	// Lightweight whole-document literal integrity verification on the stitched output.
	// Evaluate invariants present in req.Text independently of RequiredKeywords absent from req.Text.
	presentKeywords := keywordsPresentIn(req.RequiredKeywords, req.Text)
	if stitchIssues := checkLiteralRetention(req.Text, final, presentKeywords); len(stitchIssues) > 0 {
		out.Compiled = req.Text
		out.Strategy = "passthrough"
		out.AdoptedChunks = 0
		out.FallbackChunks = totalChunks
		out.TotalChunks = totalChunks
		out.Reason = fmt.Sprintf("分块拼接触发整文不变量校验失败，已安全回退原文（%s）", strings.Join(stitchIssues, "；"))
		if origIssues := checkLiteralRetention(req.Text, req.Text, req.RequiredKeywords); len(origIssues) > 0 {
			out.Validation = newValidation("failed", "local_checks", origIssues...)
			_ = fillCompileStats(&out, req.Text, p.TokenEncoding)
			out.Audit = validationSummary(out.Validation)
			out.ElapsedMs = time.Since(startedAt).Milliseconds()
			if req.StrictGate {
				return out, &ValidationError{Validation: out.Validation}
			}
			return out, nil
		}
		out.Validation = newValidation("passed", "local_checks")
		if err := fillCompileStats(&out, req.Text, p.TokenEncoding); err != nil {
			out.ElapsedMs = time.Since(startedAt).Milliseconds()
			return out, err
		}
		out.Audit = validationSummary(out.Validation)
		out.ElapsedMs = time.Since(startedAt).Milliseconds()
		return out, nil
	}
	if origIssues := checkLiteralRetention(req.Text, req.Text, req.RequiredKeywords); len(origIssues) > 0 {
		out.Validation = newValidation("failed", "local_checks", origIssues...)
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
	if adopted < totalChunks {
		out.Reason = fmt.Sprintf("分块校验：%d 块中 %d 块通过并采用压缩结果，%d 块保留原文（%s）",
			totalChunks, adopted, totalChunks-adopted, strings.Join(fallbackNotes, "；"))
	}
	if err := fillCompileStats(&out, req.Text, p.TokenEncoding); err != nil {
		out.ElapsedMs = time.Since(startedAt).Milliseconds()
		return out, err
	}
	if out.Stats.OriginalTokens > 0 && out.Stats.CompiledTokens >= out.Stats.OriginalTokens {
		if normalizeCompileStrategy(req.Strategy) == "auto" {
			out = autoFallbackCompileResp(req, p, out)
		} else {
			out.Compiled = req.Text
			out.Strategy = "passthrough"
			out.Reason = "分块拼接后未产生净 Token 节省，已回退原文"
			_ = fillCompileStats(&out, req.Text, p.TokenEncoding)
		}
		out.AdoptedChunks = 0
		out.FallbackChunks = totalChunks
		out.TotalChunks = totalChunks
		out.Audit = validationSummary(out.Validation)
		out.ElapsedMs = time.Since(startedAt).Milliseconds()
		return out, nil
	}
	if allGenerated && adopted == totalChunks && !req.NoCache && strings.TrimSpace(rawJoined) != "" &&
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
	if req.proxyPath && proxyValidationCacheTTL > 0 && adopted == totalChunks {
		validationCache.Put(makeValidationCacheKey(req, p.ValidationMode, auditor, reader, rawJoined), cloneValidationResult(out.Validation), proxyValidationCacheTTL)
		scheduleValidationCacheSave()
	}
	out.Audit = validationSummary(out.Validation)
	out.ElapsedMs = time.Since(startedAt).Milliseconds()
	return out, nil
}
