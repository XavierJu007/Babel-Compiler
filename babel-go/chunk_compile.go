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

func chunkParamsForText(text string) (int, int, int, int, int, int) {
	if isEnglishOnlySource(text) {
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
		workCtx, cancel := context.WithCancel(context.Background())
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

func enableAutoParallelChunks(req CompileReq) CompileReq {
	switch normalizeCompileStrategy(req.Strategy) {
	case "auto", "deep":
		pThresh, secThresh, secTarget, secMin, _, _ := chunkParamsForText(req.Text)
		runes := utf8.RuneCountInString(req.Text)
		if runes > pThresh || len(autoEnglishHeadingChunks(req.Text)) >= 2 || (runes > secThresh && len(splitSectionChunks(req.Text, secTarget, secMin)) >= 2) {
			req.ParallelChunks = true
		}
	}
	return req
}

// shouldCompileInChunks 只在显式开启或 auto/deep 策略遇到超长文本/可安全分段文本时走分块并行；
// 传统空策略仍保留显式开关语义，保证既有编译行为与测试完全兼容。
func shouldCompileInChunks(req CompileReq) bool {
	s := normalizeCompileStrategy(req.Strategy)
	if s == "local" {
		return false
	}
	pThresh, secThresh, secTarget, secMin, _, _ := chunkParamsForText(req.Text)
	runes := utf8.RuneCountInString(req.Text)
	if s == "auto" || s == "deep" {
		if !req.ParallelChunks {
			return false
		}
		if runes > pThresh || len(autoEnglishHeadingChunks(req.Text)) >= 2 {
			return true
		}
		return runes > secThresh && len(splitSectionChunks(req.Text, secTarget, secMin)) >= 2
	}
	return req.ParallelChunks && runes > parallelChunkThreshold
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
	if target <= 0 {
		target = autoHeadingSectionTargetRunesEN
	}
	if minTail <= 0 {
		minTail = autoHeadingSectionMinRunesEN
	}
	mask := outlineLiteralMask(text)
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

func autoEnglishHeadingChunks(text string) []string {
	if !isEnglishOnlySource(text) || utf8.RuneCountInString(text) <= autoHeadingSectionChunkThresholdEN {
		return nil
	}
	chunks := splitHeadingSectionChunks(text, autoHeadingSectionTargetRunesEN, autoHeadingSectionMinRunesEN)
	if len(chunks) < 2 {
		return nil
	}
	return chunks
}

// splitSectionChunks 仅在代码围栏/引文之外的空行边界(\n\n)或顶层章节标题行处按目标尺寸切分，
// 用于中等长度多章节文本并行提速且绝不把同一章节或列表从中间劈开。
func splitSectionChunks(text string, target, minTail int) []string {
	if target <= 0 {
		target = autoSectionTargetRunes
	}
	if minTail <= 0 {
		minTail = autoSectionMinRunes
	}
	if utf8.RuneCountInString(text) <= target {
		return []string{text}
	}
	mask := outlineLiteralMask(text)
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
	if target <= 0 {
		target = chunkTargetRunes
	}
	if minTail <= 0 {
		minTail = chunkMinRunes
	}
	if utf8.RuneCountInString(text) <= target {
		return []string{text}
	}
	mask := outlineLiteralMask(text)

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
	s := normalizeCompileStrategy(req.Strategy)
	pThresh, _, secTarget, secMin, chunkTarget, chunkMin := chunkParamsForText(req.Text)
	if (s == "auto" || s == "deep") && utf8.RuneCountInString(req.Text) <= pThresh {
		if chunks := autoEnglishHeadingChunks(req.Text); len(chunks) >= 2 {
			return chunks
		}
		if sec := splitSectionChunks(req.Text, secTarget, secMin); len(sec) >= 2 {
			return sec
		}
	}
	if s == "auto" || s == "deep" {
		return splitCompileChunksWithMin(req.Text, chunkTarget, chunkMin)
	}
	return splitCompileChunks(req.Text, chunkTargetRunes)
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
			out, genErr = generateBabelCandidateStreamWithHint(workCtx, p, dialect, chunks[idx], chunkHint, *live)
		} else {
			out, genErr = generateBabelCandidateWithHint(workCtx, p, dialect, chunks[idx], chunkHint)
		}
		release()
		if genErr != nil {
			return out, genErr
		}
		if !noCache && strings.TrimSpace(out) != "" {
			now := time.Now()
			cacheMutex.Lock()
			diskCache[chunkKey] = CacheEntry{
				Compiled:   out,
				Model:      p.Model,
				Mode:       dialect.Name,
				CreatedAt:  now.Format(time.RFC3339),
				LastAccess: now.Unix(),
			}
			evictCacheIfNeededLocked()
			cacheMutex.Unlock()
			scheduleDiskCacheSave()
		}
		return out, nil
	}

	if !noCache && live == nil && chunkKey != "" {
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
