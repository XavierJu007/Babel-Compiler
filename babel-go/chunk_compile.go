package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	parallelChunkThreshold             = 2000
	chunkTargetRunes                   = 1000
	chunkMinRunes                      = 600
	autoSectionChunkThreshold          = 900
	autoSectionTargetRunes             = 440
	autoSectionMinRunes                = 240
	parallelChunkThresholdEN           = 5000
	chunkTargetRunesEN                 = 2500
	chunkMinRunesEN                    = 1400
	autoSectionChunkThresholdEN        = 2800
	autoSectionTargetRunesEN           = 1200
	autoSectionMinRunesEN              = 600
	autoHeadingSectionChunkThresholdEN = 1500
	autoHeadingSectionTargetRunesEN    = 500
	autoHeadingSectionMinRunesEN       = 280
	parallelChunkWorkers               = 6
	defaultChunkMaxConcurrency         = 16
)

func chunkParamsForLanguage(englishOnly bool) (int, int, int, int, int, int) {
	if englishOnly {
		return parallelChunkThresholdEN, autoSectionChunkThresholdEN, autoSectionTargetRunesEN, autoSectionMinRunesEN, chunkTargetRunesEN, chunkMinRunesEN
	}
	return parallelChunkThreshold, autoSectionChunkThreshold, autoSectionTargetRunes, autoSectionMinRunes, chunkTargetRunes, chunkMinRunes
}

// chunkCompileSem isolates chunked sub-tasks from proxyCompileSem so a caller
// already holding a proxyCompileSem slot can never self-deadlock on nested acquire.
var chunkCompileSem = newCompileSemaphore(envPositiveInt("BABEL_CHUNK_MAX_CONCURRENCY", defaultChunkMaxConcurrency))

type chunkFlightCall struct {
	done   chan struct{}
	result string
	err    error
	active int
	cancel context.CancelFunc
}

type chunkFlightGroup struct {
	mu    sync.Mutex
	calls map[string]*chunkFlightCall
}

// Do deduplicates concurrent compilation of identical document chunks across
// overlapping requests while keeping per-caller cancellation safe.
func (g *chunkFlightGroup) Do(ctx context.Context, key string, fn func(context.Context) (string, error)) (string, bool, error) {
	if ctx.Err() != nil {
		return "", false, ctx.Err()
	}
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*chunkFlightCall)
	}
	c, shared := g.calls[key]
	if shared {
		c.active++
	} else {
		workCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		c = &chunkFlightCall{done: make(chan struct{}), active: 1, cancel: cancel}
		g.calls[key] = c
		go func() {
			defer cancel()
			c.result, c.err = fn(workCtx)
			g.mu.Lock()
			if g.calls[key] == c {
				delete(g.calls, key)
			}
			g.mu.Unlock()
			close(c.done)
		}()
	}
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		c.active--
		if c.active == 0 {
			c.cancel()
			if g.calls[key] == c {
				delete(g.calls, key)
			}
		}
		g.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return "", shared, ctx.Err()
	case <-c.done:
		return c.result, shared, c.err
	}
}

var chunkFlight chunkFlightGroup

type compileChunkPlan struct {
	text         string
	strategy     string
	runes        int
	englishOnly  bool
	pThresh      int
	secThresh    int
	secTarget    int
	secMin       int
	chunkTarget  int
	chunkMin     int
	shouldChunk  bool
	chunks       []string
	mask         []bool
	maskComputed bool
}

func chunkLiteralMask(text string) []bool {
	hasJSONDelim := strings.Contains(text, "{") || strings.Contains(text, "[")
	mask, codeMask := outlineLiteralMaskWithCode(text, hasJSONDelim)
	if len(text) == 0 {
		return mask
	}
	if len(mask) != len(text) {
		m := make([]bool, len(text))
		copy(m, mask)
		mask = m
	}
	fmEnd := frontmatterEndOffset(text)
	if fmEnd > 0 {
		// Protect every byte inside YAML frontmatter while leaving the trailing newline
		// after closing '---' unmasked so chunk splitters may break cleanly right after it.
		fmMaskEnd := fmEnd
		if fmMaskEnd <= len(text) && text[fmMaskEnd-1] == '\n' {
			fmMaskEnd--
			if fmMaskEnd > 0 && text[fmMaskEnd-1] == '\r' {
				fmMaskEnd--
			}
		}
		markMaskSpan(mask, 0, fmMaskEnd)
	}
	if hasJSONDelim {
		for _, span := range findValidJSONSpansOutsideFences(text, mask, codeMask, fmEnd) {
			markMaskSpan(mask, span[0], span[1])
		}
	}
	return mask
}

func (p *compileChunkPlan) literalMask() []bool {
	if !p.maskComputed {
		p.mask = chunkLiteralMask(p.text)
		p.maskComputed = true
	}
	return p.mask
}

func (p *compileChunkPlan) selectChunks() []string {
	if len(p.chunks) >= 2 {
		return p.chunks
	}
	if p.strategy == "auto" || p.strategy == "deep" {
		if p.runes <= p.pThresh {
			if p.englishOnly && p.runes > autoHeadingSectionChunkThresholdEN {
				if chunks := splitHeadingSectionChunksWithMask(p.text, autoHeadingSectionTargetRunesEN, autoHeadingSectionMinRunesEN, p.literalMask()); len(chunks) >= 2 {
					p.chunks = chunks
					return chunks
				}
			}
			if sec := splitSectionChunksWithMask(p.text, p.secTarget, p.secMin, p.literalMask()); len(sec) >= 2 {
				p.chunks = sec
				return sec
			}
		}
		return splitCompileChunksWithMinAndMask(p.text, p.chunkTarget, p.chunkMin, p.literalMask())
	}
	return splitCompileChunksWithMinAndMask(p.text, chunkTargetRunes, chunkMinRunes, p.literalMask())
}

func newCompileChunkPlan(req CompileReq, autoEnable bool) (CompileReq, compileChunkPlan) {
	s := normalizeCompileStrategy(req.Strategy)
	plan := compileChunkPlan{text: req.Text, strategy: s}
	if s == "local" {
		return req, plan
	}
	plan.englishOnly = isEnglishOnlySource(req.Text)
	plan.pThresh, plan.secThresh, plan.secTarget, plan.secMin, plan.chunkTarget, plan.chunkMin = chunkParamsForLanguage(plan.englishOnly)
	plan.runes = utf8.RuneCountInString(req.Text)
	if s == "auto" || s == "deep" {
		if !autoEnable && !req.ParallelChunks {
			return req, plan
		}
		if plan.runes > plan.pThresh {
			if autoEnable {
				req.ParallelChunks = true
			}
			plan.shouldChunk = true
			return req, plan
		}
		if plan.englishOnly && plan.runes > autoHeadingSectionChunkThresholdEN {
			if chunks := splitHeadingSectionChunksWithMask(req.Text, autoHeadingSectionTargetRunesEN, autoHeadingSectionMinRunesEN, plan.literalMask()); len(chunks) >= 2 {
				if autoEnable {
					req.ParallelChunks = true
				}
				plan.shouldChunk = true
				plan.chunks = chunks
				return req, plan
			}
		}
		if plan.runes > plan.secThresh {
			if chunks := splitSectionChunksWithMask(req.Text, plan.secTarget, plan.secMin, plan.literalMask()); len(chunks) >= 2 {
				if autoEnable {
					req.ParallelChunks = true
				}
				plan.shouldChunk = true
				plan.chunks = chunks
				return req, plan
			}
		}
		return req, plan
	}
	plan.shouldChunk = req.ParallelChunks && plan.runes > parallelChunkThreshold
	return req, plan
}

func enableAutoParallelChunks(req CompileReq) CompileReq {
	updated, _ := newCompileChunkPlan(req, true)
	return updated
}

// shouldCompileInChunks 只在显式开启或 auto/deep 策略遇到超长文本/可安全分段文本时走分块并行；
// 传统空策略仍保留显式开关语义，保证既有编译行为与测试完全兼容。
func shouldCompileInChunks(req CompileReq) bool {
	_, plan := newCompileChunkPlan(req, false)
	return plan.shouldChunk
}

var topLevelSectionHeadingRE = regexp.MustCompile(`^(?:#{1,3}\s|[一二三四五六七八九十]+、|第[一二三四五六七八九十\d]+[章节部分])`)

// topLevelHeadingOffsets 返回代码块/引文之外的顶层章节标题行起始字节偏移。
func topLevelHeadingOffsets(text string, mask []bool) []int {
	var offsets []int
	pos := 0
	for pos <= len(text) {
		relNL := strings.IndexByte(text[pos:], '\n')
		var lineEnd int
		if relNL < 0 {
			lineEnd = len(text)
		} else {
			lineEnd = pos + relNL
		}
		if pos < len(text) && (pos >= len(mask) || !mask[pos]) {
			line := strings.TrimRight(text[pos:lineEnd], "\r")
			if topLevelSectionHeadingRE.MatchString(line) {
				offsets = append(offsets, pos)
			}
		}
		if relNL < 0 {
			break
		}
		pos = lineEnd + 1
	}
	return offsets
}

// splitHeadingSectionChunks 仅在顶层标题起始行之前按目标长度切分，保持每块自包含且不破坏围栏/行内字面量。
func splitHeadingSectionChunks(text string, target, minTail int) []string {
	return splitHeadingSectionChunksWithMask(text, target, minTail, nil)
}

func splitHeadingSectionChunksWithMask(text string, target, minTail int, mask []bool) []string {
	if target <= 0 {
		target = autoHeadingSectionTargetRunesEN
	}
	if minTail <= 0 {
		minTail = autoHeadingSectionMinRunesEN
	}
	if mask == nil {
		mask = chunkLiteralMask(text)
	}
	offsets := topLevelHeadingOffsets(text, mask)
	if len(offsets) < 2 {
		return []string{text}
	}
	var chunks []string
	chunkStart := 0
	for _, pos := range offsets {
		if pos > chunkStart && utf8.RuneCountInString(text[chunkStart:pos]) >= target {
			chunks = append(chunks, text[chunkStart:pos])
			chunkStart = pos
		}
	}
	if chunkStart < len(text) {
		chunks = append(chunks, text[chunkStart:])
	}
	if len(chunks) < 2 {
		return []string{text}
	}
	if utf8.RuneCountInString(chunks[len(chunks)-1]) < minTail {
		chunks[len(chunks)-2] += chunks[len(chunks)-1]
		chunks = chunks[:len(chunks)-1]
	}
	if len(chunks) < 2 {
		return []string{text}
	}
	return chunks
}

// splitSectionChunks 仅在代码围栏/引文之外的空行边界(\n\n)或顶层章节标题行处按目标尺寸切分，
// 用于中等长度多章节文本并行提速且绝不把同一章节或列表从中间劈开。
func splitSectionChunks(text string, target, minTail int) []string {
	return splitSectionChunksWithMask(text, target, minTail, nil)
}

func splitSectionChunksWithMask(text string, target, minTail int, mask []bool) []string {
	if target <= 0 {
		target = autoSectionTargetRunes
	}
	if minTail <= 0 {
		minTail = autoSectionMinRunes
	}
	if utf8.RuneCountInString(text) <= target {
		return []string{text}
	}
	if mask == nil {
		mask = chunkLiteralMask(text)
	}
	var chunks []string
	chunkStart := 0
	runes := 0
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		last := i + size - 1
		runes++
		if size == 1 && text[i] == '\n' && (i >= len(mask) || !mask[i]) {
			// Match blank line ("\n\n" or "\r\n\r\n") and advance break past consecutive blank lines.
			nextIdx := i + 1
			isBlankSep := false
			if nextIdx < len(text) && text[nextIdx] == '\n' && (nextIdx >= len(mask) || !mask[nextIdx]) {
				isBlankSep = true
			} else if nextIdx+1 < len(text) && text[nextIdx] == '\r' && text[nextIdx+1] == '\n' && (nextIdx >= len(mask) || !mask[nextIdx]) {
				isBlankSep = true
			}
			if isBlankSep && runes >= target {
				breakAt := nextIdx
				for breakAt < len(text) && (text[breakAt] == '\n' || text[breakAt] == '\r') && (breakAt >= len(mask) || !mask[breakAt]) {
					breakAt++
				}
				if breakAt < len(text) {
					chunks = append(chunks, text[chunkStart:breakAt])
					chunkStart = breakAt
					runes = 0
					i = breakAt
					continue
				}
			}
			if !isBlankSep && runes >= target && nextIdx < len(text) && (nextIdx >= len(mask) || !mask[nextIdx]) {
				rest := text[nextIdx:]
				if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
					rest = rest[:nl]
				}
				rest = strings.TrimRight(rest, "\r")
				if topLevelSectionHeadingRE.MatchString(rest) {
					chunks = append(chunks, text[chunkStart:nextIdx])
					chunkStart = nextIdx
					runes = 0
					i = nextIdx
					continue
				}
			}
		}
		i = last + 1
	}
	if chunkStart < len(text) {
		chunks = append(chunks, text[chunkStart:])
	}
	if len(chunks) < 2 {
		return []string{text}
	}
	if utf8.RuneCountInString(chunks[len(chunks)-1]) < minTail {
		chunks[len(chunks)-2] += chunks[len(chunks)-1]
		chunks = chunks[:len(chunks)-1]
	}
	if len(chunks) < 2 {
		return []string{text}
	}
	return chunks
}

// splitCompileChunks 只在「代码围栏/引文之外」的换行处切分，
// 目标大小约 1000 runes，绝不把受保护片段切开。
func splitCompileChunks(text string, target int) []string {
	return splitCompileChunksWithMin(text, target, chunkMinRunes)
}

func splitCompileChunksWithMin(text string, target, minTail int) []string {
	return splitCompileChunksWithMinAndMask(text, target, minTail, nil)
}

func splitCompileChunksWithMinAndMask(text string, target, minTail int, mask []bool) []string {
	if target <= 0 {
		target = chunkTargetRunes
	}
	if minTail <= 0 {
		minTail = chunkMinRunes
	}
	if utf8.RuneCountInString(text) <= target {
		return []string{text}
	}
	if mask == nil {
		mask = chunkLiteralMask(text)
	}

	// 增量累加 rune 数，避免在每个换行上重扫整段前缀（原实现是 O(N²)）。
	// 优先在空行段落边界切分（runes >= target*3/4），无空行时在 runes >= target 回退切分。
	var chunks []string
	chunkStart := 0
	runes := 0
	softTarget := target * 3 / 4
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		last := i + size - 1
		runes++
		if size == 1 && text[i] == '\n' && (i >= len(mask) || !mask[i]) {
			nextIsBlank := i+1 < len(text) && (text[i+1] == '\n' || (text[i+1] == '\r' && i+2 < len(text) && text[i+2] == '\n'))
			if (nextIsBlank && runes >= softTarget) || runes >= target {
				breakAt := i + 1
				chunks = append(chunks, text[chunkStart:breakAt])
				chunkStart = breakAt
				runes = 0
			}
		}
		i = last + 1
	}
	if chunkStart < len(text) {
		chunks = append(chunks, text[chunkStart:])
	}
	if len(chunks) < 2 {
		return []string{text}
	}
	// 尾块过短时并回前一块：省掉一次带完整系统提示词的 LLM 往返。
	if len(chunks) >= 2 && utf8.RuneCountInString(chunks[len(chunks)-1]) < minTail {
		chunks[len(chunks)-2] += chunks[len(chunks)-1]
		chunks = chunks[:len(chunks)-1]
	}
	return chunks
}

type chunkStreamHooks struct {
	onProgress     func(done, total int)
	onOrderedChunk func(chunk string)
	onFirstDelta   func(delta string)
	onFirstReset   func()
	onAllGenerated func()
}

// generateBabelCandidateParallel 对超长文档做 Map-Reduce：
// 分块并行生成，再按原顺序拼接；整体语义/字面量校验仍由调用方对全文执行一次。
func generateBabelCandidateParallel(ctx context.Context, p Profile, dialect Dialect, original string) (string, error) {
	chunks := splitCompileChunks(original, chunkTargetRunes)
	return runParallelChunkGeneration(ctx, p, dialect, original, chunks, false)
}

func selectChunksForReq(req CompileReq) []string {
	_, plan := newCompileChunkPlan(req, false)
	return plan.selectChunks()
}

func generateBabelCandidateParallelForReq(ctx context.Context, req CompileReq, p Profile, dialect Dialect, original string) (string, error) {
	chunks := selectChunksForReq(req)
	return runParallelChunkGenerationWithOptions(ctx, p, dialect, original, chunks, true, req.NoCache, chunkStreamHooks{})
}

func generateBabelCandidateParallelForReqStream(ctx context.Context, req CompileReq, p Profile, dialect Dialect, original string, hooks chunkStreamHooks) (string, error) {
	chunks := selectChunksForReq(req)
	return runParallelChunkGenerationWithOptions(ctx, p, dialect, original, chunks, true, req.NoCache, hooks)
}

func runParallelChunkGeneration(ctx context.Context, p Profile, dialect Dialect, original string, chunks []string, continuationHint bool) (string, error) {
	return runParallelChunkGenerationWithOptions(ctx, p, dialect, original, chunks, continuationHint, false, chunkStreamHooks{})
}

func runParallelChunkGenerationWithHooks(ctx context.Context, p Profile, dialect Dialect, original string, chunks []string, continuationHint bool, hooks chunkStreamHooks) (string, error) {
	return runParallelChunkGenerationWithOptions(ctx, p, dialect, original, chunks, continuationHint, false, hooks)
}

func chunkPromptHintAndKey(dialect Dialect, p Profile, chunks []string, idx int, englishOnly, continuationHint bool) (chunkHint string, chunkKey string) {
	chunkRole := "continuation"
	if idx == 0 {
		chunkRole = "first"
	}
	if continuationHint {
		if idx == 0 {
			if englishOnly {
				chunkHint = "Part of a multi-section doc (opening section): compress only this section in terse English; use short reorganized headings (do not copy full source chapter titles)."
			} else {
				chunkHint = "长文档首段:仅压缩本段;每类主题仅用1个2~3字新语义标签建├分支(严禁照抄原文完整章节名),禁止把每个编号条都单独写成├行,按主题合并为1~2个├/└块并用;同行串联。"
			}
		} else {
			if englishOnly {
				chunkHint = "Multi-section doc continuation: compress only this section in terse English (ZERO Chinese); do not repeat the global document header or copy full source chapter titles."
			} else {
				chunkHint = "长文档续写段:仅压缩本段并用├或└承接,每类主题仅用1个2~3字新语义标签(严禁照抄原文完整章节名或作首行标题如勿写执行流程:/职责边界:),禁止把每个编号条都单独写成├行,按主题合并为1~2个├/└块并用;同行串联,禁重复总标题。"
			}
		}
	}
	chunkKey = makeChunkCacheKey(dialect, p, chunks[idx], chunkRole, englishOnly, chunkHint)
	return chunkHint, chunkKey
}

func chunkShrinks(src, cand, encoding string) bool {
	if strings.TrimSpace(cand) == "" {
		return false
	}
	srcMeasure, sErr := measureTokens(src, encoding)
	candMeasure, cErr := measureTokens(cand, encoding)
	return sErr == nil && cErr == nil && srcMeasure.Tokens > 0 && candMeasure.Tokens < srcMeasure.Tokens
}

func cacheChunkCandidate(dialect Dialect, p Profile, chunks []string, idx int, englishOnly, continuationHint bool, compiled string) {
	if strings.TrimSpace(compiled) == "" {
		return
	}
	_, chunkKey := chunkPromptHintAndKey(dialect, p, chunks, idx, englishOnly, continuationHint)
	if chunkKey == "" {
		return
	}
	now := time.Now()
	cacheMutex.Lock()
	setDiskCacheEntryLocked(chunkKey, CacheEntry{
		Compiled:   compiled,
		Model:      p.Model,
		Mode:       dialect.Name,
		CreatedAt:  now.Format(time.RFC3339),
		LastAccess: now.Unix(),
	})
	evictCacheIfNeededLocked()
	cacheMutex.Unlock()
	scheduleDiskCacheSave()
}

func deleteDiskCacheEntryIfMatch(key, expectedCompiled string) {
	if key == "" {
		return
	}
	cacheMutex.Lock()
	syncDiskCacheTrackerLocked()
	prev, exists := diskCache[key]
	deleted := false
	if exists && (expectedCompiled == "" || prev.Compiled == expectedCompiled) {
		diskCacheTrackedBytes -= cacheEntryApproxBytes(key, prev)
		if diskCacheTrackedBytes < 0 {
			diskCacheTrackedBytes = 0
		}
		delete(diskCache, key)
		diskCacheTrackedLen = len(diskCache)
		diskCacheCount.Store(int64(diskCacheTrackedLen))
		deleted = true
	}
	cacheMutex.Unlock()
	if deleted {
		scheduleDiskCacheSave()
	}
}

func generateChunk(ctx context.Context, p Profile, dialect Dialect, chunks []string, idx int, englishOnly, continuationHint, noCache bool, live *streamHooks) (result string, cacheHit bool, err error) {
	chunkHint, computedKey := chunkPromptHintAndKey(dialect, p, chunks, idx, englishOnly, continuationHint)
	chunkKey := ""
	if !noCache {
		chunkKey = computedKey
		cacheMutex.RLock()
		cachedEntry, ok := diskCache[chunkKey]
		cacheMutex.RUnlock()
		if ok && strings.TrimSpace(cachedEntry.Compiled) != "" {
			nowUnix := time.Now().Unix()
			if nowUnix-cachedEntry.LastAccess >= 30 {
				cacheMutex.Lock()
				if current, exists := diskCache[chunkKey]; exists && current.Compiled != "" && nowUnix-current.LastAccess >= 30 {
					current.LastAccess = nowUnix
					diskCache[chunkKey] = current
				}
				cacheMutex.Unlock()
			}
			proxyMetrics.chunkCacheHitTotal.Add(1)
			return cachedEntry.Compiled, true, nil
		}
	}
	var liveMu sync.Mutex
	callerGone := false
	defer func() {
		liveMu.Lock()
		callerGone = true
		liveMu.Unlock()
	}()
	runChunk := func(workCtx context.Context) (string, error) {
		// 使用独立的分块信号量，避免与外层 proxyCompileSem 形成嵌套死锁。
		release, acquired, canceled := chunkCompileSem.Acquire(workCtx, proxyCompileQueueTimeout)
		if canceled {
			return "", workCtx.Err()
		}
		if !acquired {
			return "", fmt.Errorf("编译并发队列繁忙，分块编译已中止")
		}
		var out string
		var genErr error
		if live != nil {
			guarded := streamHooks{
				onStage: func(stage string) {
					if live.onStage == nil {
						return
					}
					liveMu.Lock()
					if !callerGone && ctx.Err() == nil {
						live.onStage(stage)
					}
					liveMu.Unlock()
				},
				onDelta: func(delta string) {
					if live.onDelta == nil {
						return
					}
					liveMu.Lock()
					if !callerGone && ctx.Err() == nil {
						live.onDelta(delta)
					}
					liveMu.Unlock()
				},
				onReset: func() {
					if live.onReset == nil {
						return
					}
					liveMu.Lock()
					if !callerGone && ctx.Err() == nil {
						live.onReset()
					}
					liveMu.Unlock()
				},
			}
			out, genErr = generateBabelCandidateStreamWithHint(workCtx, p, dialect, chunks[idx], chunkHint, guarded)
		} else {
			out, genErr = generateBabelCandidateWithHint(workCtx, p, dialect, chunks[idx], chunkHint)
		}
		release()
		if genErr != nil {
			return out, genErr
		}
		return out, nil
	}

	if !noCache && chunkKey != "" {
		var shared bool
		result, shared, err = chunkFlight.Do(ctx, chunkKey, runChunk)
		if shared && err == nil {
			proxyMetrics.chunkSingleflightSavedTotal.Add(1)
		}
		return result, shared && err == nil, err
	}
	result, err = runChunk(ctx)
	return result, false, err
}

func runParallelChunkGenerationWithOptions(ctx context.Context, p Profile, dialect Dialect, original string, chunks []string, continuationHint, noCache bool, hooks chunkStreamHooks) (string, error) {
	if len(chunks) < 2 {
		out, err := generateBabelCandidate(ctx, p, dialect, original)
		if err == nil && hooks.onOrderedChunk != nil {
			hooks.onOrderedChunk(out)
		}
		return out, err
	}
	results := make([]string, len(chunks))
	errs := make([]error, len(chunks))
	ready := make([]bool, len(chunks))
	var emitMu sync.Mutex
	doneCount := 0
	nextEmit := 0
	firstStreamed := false

	// 任意一块失败立即取消其余块，避免继续烧上游配额。
	chunkCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	workers := parallelChunkWorkers
	if workers > len(chunks) {
		workers = len(chunks)
	}
	englishOnly := isEnglishOnlySource(original)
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
				if err := chunkCtx.Err(); err != nil {
					errs[idx] = err
					return
				}
				var live *streamHooks
				if idx == 0 && hooks.onFirstDelta != nil {
					live = &streamHooks{onDelta: hooks.onFirstDelta, onReset: hooks.onFirstReset}
				}
				res, cacheHit, err := generateChunk(chunkCtx, p, dialect, chunks, idx, englishOnly, continuationHint, noCache, live)
				if err != nil {
					if err == context.Canceled && chunkCtx.Err() == nil && ctx.Err() != nil {
						err = ctx.Err()
					}
					errs[idx] = err
					cancel()
					return
				}
				results[idx] = res
				if !noCache && !cacheHit && chunkShrinks(chunks[idx], res, p.TokenEncoding) {
					cacheChunkCandidate(dialect, p, chunks, idx, englishOnly, continuationHint, res)
				}
				if hooks.onProgress != nil || hooks.onOrderedChunk != nil {
					emitMu.Lock()
					doneCount++
					if idx == 0 {
						firstStreamed = !cacheHit
					}
					if hooks.onProgress != nil {
						hooks.onProgress(doneCount, len(chunks))
					}
					if hooks.onOrderedChunk != nil {
						ready[idx] = true
						for nextEmit < len(chunks) && ready[nextEmit] {
							if nextEmit == 0 && firstStreamed {
								nextEmit++
								continue
							}
							seg := results[nextEmit]
							if nextEmit > 0 {
								seg = "\n" + seg
							}
							hooks.onOrderedChunk(seg)
							nextEmit++
						}
					}
					emitMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	firstCanceledIdx := -1
	for idx, err := range errs {
		if err == nil {
			continue
		}
		if !errors.Is(err, context.Canceled) {
			return "", fmt.Errorf("第 %d 块编译失败: %w", idx+1, err)
		}
		if firstCanceledIdx < 0 {
			firstCanceledIdx = idx
		}
	}
	if firstCanceledIdx >= 0 {
		return "", fmt.Errorf("第 %d 块编译失败: %w", firstCanceledIdx+1, errs[firstCanceledIdx])
	}
	return strings.Join(results, "\n"), nil
}

type parallelChunkPartialResult struct {
	Compiled       string
	AllGenerated   bool
	AllCacheHit    bool
	AdoptedChunks  int
	FallbackChunks int
	TotalChunks    int
	Reason         string
}

func trimChunkSourceForStitch(src string, isLast bool) string {
	if isLast {
		return strings.TrimRight(src, "\r\n")
	}
	// Preserve blank-line (\n\n) boundaries between blocks when joining with "\n".
	return strings.TrimSuffix(strings.TrimSuffix(src, "\n"), "\r")
}

// runParallelChunkGenerationPartial compiles each chunk independently without canceling
// healthy siblings on single-chunk failure. Passing chunks are adopted while only failing
// chunks fall back verbatim to their original source text.
func runParallelChunkGenerationPartial(ctx context.Context, req CompileReq, p Profile, dialect Dialect, chunks []string, hooks chunkStreamHooks) (parallelChunkPartialResult, error) {
	if len(chunks) < 2 {
		out, err := generateBabelCandidate(ctx, p, dialect, req.Text)
		if err == nil && hooks.onOrderedChunk != nil {
			hooks.onOrderedChunk(out)
		}
		return parallelChunkPartialResult{
			Compiled:     out,
			AllGenerated: err == nil,
		}, err
	}

	type partialChunkOutcome struct {
		source    string
		candidate string
		cacheHit  bool
		adopted   bool
		genErr    error
		note      string
	}
	outcomes := make([]partialChunkOutcome, len(chunks))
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
	checkChunkLocal := req.AutoRepairLiterals || len(req.RequiredKeywords) > 0
	checkChunkShrink := normalizeCompileStrategy(req.Strategy) == "auto" || req.SkipAuditIfNotShorter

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
				outcomes[idx].source = src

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
				cand, cacheHit, genErr := generateChunk(ctx, p, dialect, chunks, idx, englishOnly, true, req.NoCache, live)
				if genErr != nil {
					if ctx.Err() != nil {
						return
					}
					outcomes[idx].genErr = genErr
					outcomes[idx].note = "生成失败: " + genErr.Error()
				} else {
					outcomes[idx].candidate = cand
					outcomes[idx].cacheHit = cacheHit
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
						if outcomes[nextEmit].genErr == nil && !(nextEmit == 0 && firstStreamed) {
							seg := outcomes[nextEmit].candidate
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

				if checkChunkShrink {
					srcMeasure, sErr := measureTokens(src, p.TokenEncoding)
					candMeasure, cErr := measureTokens(cand, p.TokenEncoding)
					if sErr == nil && cErr == nil && candMeasure.Tokens >= srcMeasure.Tokens {
						if !req.NoCache && cacheHit {
							_, chunkKey := chunkPromptHintAndKey(dialect, p, chunks, idx, englishOnly, true)
							deleteDiskCacheEntryIfMatch(chunkKey, cand)
						}
						outcomes[idx].note = "未缩短"
						continue
					}
				}

				kw := keywordsPresentIn(req.RequiredKeywords, src)
				if checkChunkLocal {
					issues := checkDeterministicInvariants(src, cand, kw)
					if len(issues) > 0 && req.AutoRepairLiterals && ctx.Err() == nil {
						relGen, acqGen, canGen := chunkCompileSem.Acquire(ctx, proxyCompileQueueTimeout)
						if canGen {
							return
						}
						if acqGen {
							repaired, repErr := repairLiteralInvariants(ctx, p, dialect, src, cand, issues)
							relGen()
							if ctx.Err() != nil {
								return
							}
							if repErr == nil && strings.TrimSpace(repaired) != "" {
								srcMeasure, sErr := measureTokens(src, p.TokenEncoding)
								repMeasure, rErr := measureTokens(repaired, p.TokenEncoding)
								if sErr == nil && rErr == nil && repMeasure.Tokens < srcMeasure.Tokens &&
									len(checkDeterministicInvariants(src, repaired, kw)) == 0 &&
									len(babelStructureIssues(src, repaired)) == 0 {
									proxyMetrics.literalRepairSuccessTotal.Add(1)
									cand = repaired
									outcomes[idx].candidate = repaired
									issues = nil
								}
							}
						}
					}
					if len(issues) > 0 {
						if !req.NoCache && cacheHit {
							_, chunkKey := chunkPromptHintAndKey(dialect, p, chunks, idx, englishOnly, true)
							deleteDiskCacheEntryIfMatch(chunkKey, cand)
						}
						outcomes[idx].note = "本地字面量不变量未通过: " + issues[0]
						continue
					}
				}

				outcomes[idx].adopted = true
				if !req.NoCache {
					if chunkShrinks(src, cand, p.TokenEncoding) && len(checkLiteralRetention(src, cand, kw)) == 0 {
						cacheChunkCandidate(dialect, p, chunks, idx, englishOnly, true, cand)
					} else if cacheHit {
						_, chunkKey := chunkPromptHintAndKey(dialect, p, chunks, idx, englishOnly, true)
						deleteDiskCacheEntryIfMatch(chunkKey, cand)
					}
				}
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return parallelChunkPartialResult{}, err
	}

	allGenerated := true
	allCacheHit := true
	allGenFailed := true
	firstGenFailIdx := -1
	adopted := 0
	parts := make([]string, len(outcomes))
	var fallbackNotes []string
	for i, o := range outcomes {
		if o.genErr != nil {
			allGenerated = false
			if firstGenFailIdx < 0 {
				firstGenFailIdx = i
			}
		} else {
			allGenFailed = false
		}
		if !o.cacheHit {
			allCacheHit = false
		}
		if o.adopted {
			adopted++
			parts[i] = o.candidate
		} else {
			parts[i] = trimChunkSourceForStitch(o.source, i == len(outcomes)-1)
			note := o.note
			if note == "" {
				note = "保留原文"
			}
			fallbackNotes = append(fallbackNotes, fmt.Sprintf("第%d块 %s", i+1, note))
		}
	}

	if allGenFailed && firstGenFailIdx >= 0 {
		return parallelChunkPartialResult{
			TotalChunks:    len(outcomes),
			FallbackChunks: len(outcomes),
		}, fmt.Errorf("第 %d 块编译失败: %w", firstGenFailIdx+1, outcomes[firstGenFailIdx].genErr)
	}

	if adopted == 0 {
		return parallelChunkPartialResult{
			Compiled:       req.Text,
			AllGenerated:   allGenerated,
			AllCacheHit:    allCacheHit,
			AdoptedChunks:  0,
			FallbackChunks: len(outcomes),
			TotalChunks:    len(outcomes),
			Reason:         fmt.Sprintf("分块编译：全部 %d 块均未采纳，已回退原文（%s）", len(outcomes), strings.Join(fallbackNotes, "；")),
		}, nil
	}

	final := strings.Join(parts, "\n")
	reason := ""
	if adopted < len(outcomes) {
		reason = fmt.Sprintf("分块编译：%d 块中 %d 块采用压缩结果，%d 块保留原文（%s）",
			len(outcomes), adopted, len(outcomes)-adopted, strings.Join(fallbackNotes, "；"))
	}

	// Always verify whole-document literal/fence integrity and net token savings before
	// returning or caching, even when all chunks adopted, and independently of RequiredKeywords
	// absent from req.Text.
	presentKeywords := keywordsPresentIn(req.RequiredKeywords, req.Text)
	if stitchIssues := checkLiteralRetention(req.Text, final, presentKeywords); len(stitchIssues) > 0 {
		return parallelChunkPartialResult{
			Compiled:       req.Text,
			AllGenerated:   allGenerated,
			AllCacheHit:    allCacheHit,
			AdoptedChunks:  0,
			FallbackChunks: len(outcomes),
			TotalChunks:    len(outcomes),
			Reason:         fmt.Sprintf("分块拼接触发整文不变量校验失败，已安全回退原文（%s）", strings.Join(stitchIssues, "；")),
		}, nil
	}
	origMeasure, oErr := measureTokens(req.Text, p.TokenEncoding)
	finalMeasure, fErr := measureTokens(final, p.TokenEncoding)
	if oErr == nil && fErr == nil && origMeasure.Tokens > 0 && finalMeasure.Tokens >= origMeasure.Tokens {
		return parallelChunkPartialResult{
			Compiled:       req.Text,
			AllGenerated:   allGenerated,
			AllCacheHit:    allCacheHit,
			AdoptedChunks:  0,
			FallbackChunks: len(outcomes),
			TotalChunks:    len(outcomes),
			Reason:         "分块拼接后未产生净 Token 节省，已回退原文",
		}, nil
	}

	return parallelChunkPartialResult{
		Compiled:       final,
		AllGenerated:   allGenerated,
		AllCacheHit:    allCacheHit,
		AdoptedChunks:  adopted,
		FallbackChunks: len(outcomes) - adopted,
		TotalChunks:    len(outcomes),
		Reason:         reason,
	}, nil
}
