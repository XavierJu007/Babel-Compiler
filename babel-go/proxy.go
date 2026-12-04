package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Keep every JSON number's original spelling. Passing unrelated fields such as
// tool enum values or integer IDs through float64 can silently change them.
func decodeProxyPayload(raw []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, fmt.Errorf("request must be a JSON object")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("request must contain exactly one JSON object")
	}
	return payload, nil
}

// marshalProxyPayload disables Go's default HTML escaping so `<`, `>`, `&` in
// code blocks, tool outputs and user prompts stay untouched in forwarded JSON.
func marshalProxyPayload(payload map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func resolveProxyDialect(r *http.Request) (Dialect, []string, error) {
	name := strings.TrimSpace(r.Header.Get("X-Babel-Dialect"))
	if name == "" {
		name = strings.TrimSpace(r.Header.Get("X-Babel-Mode"))
	}
	mode, err := normalizeDialectMode(name)
	if err != nil {
		return Dialect{}, nil, err
	}
	var domains []string
	if vals := r.Header.Values("X-Babel-Domains"); len(vals) > 0 {
		selected := strings.TrimSpace(vals[0])
		if selected != "" && !strings.EqualFold(selected, "off") && !strings.EqualFold(selected, "none") {
			domains = strings.Split(selected, ",")
		}
	} else {
		domains = snapshotProxyPolicy().DefaultDomains
	}
	filteredDomains, hasAuto := filterAndHasAutoDomainNames(domains)
	// Validate configuration before forwarding, even when every message is short.
	// Resolve legacy code-audit's default before canonicalizing to mixed. Later
	// block compilation receives explicit domain names, so the default survives.
	packs, err := resolveDomainPacks(mode, filteredDomains)
	if err != nil {
		return Dialect{}, nil, err
	}
	domains = nil
	for _, pack := range packs {
		domains = append(domains, pack.Name)
	}
	if hasAuto {
		domains = append(domains, "auto")
	}
	dialect, err := composeDialect(defaultDialectName, filteredDomains, "")
	if err != nil {
		return Dialect{}, nil, err
	}
	return dialect, domains, nil
}

func translateMessageBlock(protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string) (string, string, int, int) {
	return translateMessageBlockContext(context.Background(), protocol, role, text, p, dialect, reqKeywords, domains)
}

func translateMessageBlockContext(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string) (string, string, int, int) {
	return translateMessageBlockWithConfig(ctx, protocol, role, text, p, dialect, reqKeywords, domains, nil)
}

func translateMessageBlockWithConfig(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string, preloadedCfg *Config) (string, string, int, int) {
	return translateMessageBlockWithOptions(ctx, protocol, role, text, p, dialect, reqKeywords, domains, preloadedCfg, false)
}

func formatLocalFastRatio(origTok, compTok int, encoding string) (string, string, string) {
	enc := normalizeTokenEncoding(encoding)
	kind := "estimated"
	label := "估算"
	if enc != "estimate" {
		kind = "exact"
		label = "所选编码精确计数: " + enc
	}
	percent := 0.0
	if origTok > 0 {
		percent = (1.0 - float64(compTok)/float64(origTok)) * 100
	}
	return fmt.Sprintf("文本 Token（%s）%d→%d (减少%.1f%%)", label, origTok, compTok, percent), kind, enc
}

func tryProxyLocalFastCompress(protocol, role, text string, p Profile, dialect Dialect, domains, activeKeywords []string, reasonWhenWarm, reasonDryRun string, dryRun bool) (string, string, int, bool) {
	startedAt := time.Now()
	localComp, origTok, compTok, changed := localCompressDeterministic(text, p.TokenEncoding, activeKeywords)
	if !changed || strings.TrimSpace(localComp) == "" || (origTok > 0 && compTok >= origTok) {
		return "", "", 0, false
	}
	ratio, kind, enc := formatLocalFastRatio(origTok, compTok, p.TokenEncoding)
	logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
	decision := "local_fast"
	reason := reasonWhenWarm
	if dryRun {
		decision = "dry_run_would_adopt"
		reason = reasonDryRun
	}
	proxyMetrics.localFastTotal.Add(1)
	appendProxyLog(ProxyLog{
		ID: logID, Timestamp: time.Now().Format("15:04:05"),
		Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
		Original: text, Compiled: localComp,
		Decision:            decision,
		Reason:              reason,
		Ratio:               ratio,
		MeasurementKind:     kind,
		MeasurementEncoding: enc,
		ValidationMethod:    "local_fast",
		ElapsedMs:           time.Since(startedAt).Milliseconds(),
		Strategy:            "local_fast",
	})
	return localComp, logID, compTok, true
}

func translateToolResultBlock(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, domains, activeKeywords []string, dryRun bool) (string, string, int, int, bool) {
	if ctx != nil && ctx.Err() != nil {
		return text, "", 0, 0, false
	}
	startedAt := time.Now()
	localComp, origTok, compTok, changed := localCompressToolResult(text, p.TokenEncoding, activeKeywords)
	if !changed || strings.TrimSpace(localComp) == "" || compTok >= origTok {
		return text, "", origTok, origTok, false
	}
	ratio, kind, enc := formatLocalFastRatio(origTok, compTok, p.TokenEncoding)
	logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
	decision := "local_fast"
	reason := "历史工具输出本地无损瘦身（<1ms），跳过模型往返"
	compacted := true
	if dryRun {
		decision = "dry_run_would_adopt"
		reason = "Dry-Run 观察模式：历史工具输出本地无损瘦身可省 Token，实际已原样转发原文"
		compacted = false
	}
	proxyMetrics.localFastTotal.Add(1)
	appendProxyLog(ProxyLog{
		ID: logID, Timestamp: time.Now().Format("15:04:05"),
		Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
		Original: text, Compiled: localComp,
		Decision:            decision,
		Reason:              reason,
		Ratio:               ratio,
		MeasurementKind:     kind,
		MeasurementEncoding: enc,
		ValidationMethod:    "local_fast",
		ElapsedMs:           time.Since(startedAt).Milliseconds(),
		Strategy:            "local_tool_result",
	})
	return localComp, logID, origTok, compTok, compacted
}

func translateMessageBlockWithOptions(ctx context.Context, protocol, role, text string, p Profile, dialect Dialect, reqKeywords, domains []string, preloadedCfg *Config, dryRun bool) (string, string, int, int) {
	if ctx.Err() != nil {
		return text, "", 0, 0
	}
	origTok := countProxyTokens(text, p.TokenEncoding)
	policy := snapshotProxyPolicy()
	if utf8.RuneCountInString(strings.TrimSpace(text)) < policy.MinRunes {
		return text, "", origTok, origTok
	}

	var activeKeywords []string
	if len(reqKeywords) > 0 {
		textLower := strings.ToLower(text)
		for _, kw := range reqKeywords {
			if kw != "" && strings.Contains(textLower, strings.ToLower(kw)) {
				activeKeywords = append(activeKeywords, kw)
			}
		}
	}

	// 纯 JSON 或整体代码围栏对模型没有压缩价值，本地直接跳过；开启本地快路径时可顺手无损压缩纯 JSON。
	if policy.SkipNonProse && isNonProsePayload(text) {
		if policy.LocalFastPath {
			if compiled, logID, compTok, ok := tryProxyLocalFastCompress(
				protocol, role, text, p, dialect, domains, activeKeywords,
				"非散文/JSON 载荷本地无损压缩（<1ms），跳过模型往返",
				"Dry-Run 观察模式：非散文/JSON 本地无损压缩可省 Token，实际已原样转发原文",
				dryRun,
			); ok {
				return compiled, logID, origTok, compTok
			}
		}
		return text, "", origTok, origTok
	}
	if policy.SkipNonProse && isLiteralDominatedForAuto(measureLiteralComposition(text, p.TokenEncoding)) {
		if policy.LocalFastPath {
			if compiled, logID, compTok, ok := tryProxyLocalFastCompress(
				protocol, role, text, p, dialect, domains, activeKeywords,
				"字面量/JSON 占比较高且本地无损压缩生效（<1ms），跳过模型往返",
				"Dry-Run 观察模式：字面量/JSON 本地无损压缩可省 Token，实际已原样转发原文",
				dryRun,
			); ok {
				return compiled, logID, origTok, compTok
			}
		}
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision: "kept_original",
			Strategy: "literal_skip",
			Reason:   "受保护字面量/JSON 占比偏高，本地跳过 LLM 避免低收益往返",
		})
		return text, logID, origTok, origTok
	}

	// 单块只组合一次 dialect 与缓存键，供快路径、预热判断和 doCompileContext 复用。
	blockDialect, dialectErr := composeDialect(dialect.Name, domains, text)
	if dialectErr != nil {
		return text, "", origTok, origTok
	}
	cacheKey := makeCacheKey(blockDialect, p, text)
	disableThinking := p.DisableThinking
	reasoningEffort := p.ReasoningEffort
	pCopy := p
	req := CompileReq{
		Profile:               p.Name,
		Text:                  text,
		Mode:                  dialect.Name,
		Domains:               domains,
		StrictGate:            true,
		Strategy:              "deep",
		RequiredKeywords:      activeKeywords,
		APIKey:                p.APIKey,
		BaseURL:               p.BaseURL,
		Model:                 p.Model,
		ParallelChunks:        true,
		DisableThinking:       &disableThinking,
		ReasoningEffort:       &reasoningEffort,
		TokenEncoding:         p.TokenEncoding,
		ValidationMode:        p.ValidationMode,
		ReaderProfile:         &p.ReaderProfile,
		AuditProfile:          &p.AuditProfile,
		SkipAuditIfNotShorter: true,
		proxyPath:             true,
		preparedDialect:       &blockDialect,
		preparedCacheKey:      cacheKey,
		preparedConfig:        preloadedCfg,
		preparedProfile:       &pCopy,
	}

	// 纯内存快路径：生成缓存 + 校验缓存双命中时，完全不碰信号量与熔断器。
	if compiled, logID, compTok, hit := proxyCachedAdoptionWithOptions(protocol, role, text, p, blockDialect, domains, activeKeywords, cacheKey, preloadedCfg, dryRun); hit {
		return compiled, logID, origTok, compTok
	}

	// 负缓存命中：这段文本此前确定压不短，直接返回原文，省掉一次模型往返。
	negKey := negativeCacheKeyFromCandidateKey(cacheKey, p.TokenEncoding)
	if proxyNegativeCacheTTL > 0 && negativeCache.Get(negKey) {
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision: "kept_original",
			Strategy: "negative_cache",
			Reason:   "负缓存命中：该文本此前未产生更短候选，已保留原文",
		})
		return text, logID, origTok, origTok
	}

	// 熔断窗口内直接短路：既不排队占槽位，也不额外记录失败。
	if compilerCB.IsOpen() {
		return text, "", origTok, origTok
	}

	// 预热只覆盖「本地没有候选」的冷启动；已有缓存时走正常路径直接采用。
	if policy.AsyncWarmup && !cacheKeyHasCandidate(cacheKey) {
		reason := "已触发后台异步预热，本次保留原文直通"
		warmed := true
		if !shouldWarmupBlock(role, cacheKey) {
			warmed = false
			reason = "一次性 user 文本未达预热频次阈值，本次保留原文直通"
		} else {
			status := enqueueShadowWarmupWithKey(protocol, role, text, p, blockDialect, activeKeywords, domains, cacheKey)
			switch status {
			case warmupInFlight:
				reason = "该文本已在后台预热，本次保留原文直通"
			case warmupQueueFull:
				reason = "预热队列已满，本次保留原文直通"
			}
		}
		if policy.LocalFastPath {
			localReason := "本地无损压缩（<1ms）即时生效，同时后台预热深度编译"
			if !warmed {
				localReason = "一次性 user 文本本地无损压缩（<1ms）"
			}
			if compiled, logID, compTok, ok := tryProxyLocalFastCompress(
				protocol, role, text, p, dialect, domains, activeKeywords,
				localReason,
				"Dry-Run 观察模式：本地无损压缩（<1ms）已测算可省 Token，实际已原样转发原文",
				dryRun,
			); ok {
				return compiled, logID, origTok, compTok
			}
		}
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision: "kept_original",
			Strategy: "async_warmup",
			Reason:   reason,
		})
		return text, logID, origTok, origTok
	}

	allowed, probeID := compilerCB.Acquire()
	if !allowed {
		return text, "", origTok, origTok
	}

	res, err := doCompileContext(ctx, req)
	if errors.Is(err, errProxyCompileQueueTimeout) {
		compilerCB.ReleaseProbe(probeID)
		logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
		appendProxyLog(ProxyLog{
			ID: logID, Timestamp: time.Now().Format("15:04:05"),
			Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
			Original: text, Compiled: text,
			Decision: "kept_original",
			Strategy: "queue_timeout",
			Reason:   "编译并发队列繁忙，已保留原文",
		})
		return text, logID, origTok, origTok
	}
	if ctx.Err() != nil {
		compilerCB.ReleaseProbe(probeID)
		return text, "", origTok, origTok
	}
	if res.CacheHit {
		proxyMetrics.cacheHitTotal.Add(1)
	} else {
		proxyMetrics.cacheMissTotal.Add(1)
	}
	// A source-derived cache key is not a request ID: repeated requests must not
	// overwrite one another's provider usage in the log.
	logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
	entry := ProxyLog{
		ID: logID, Timestamp: time.Now().Format("15:04:05"),
		Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
		Original: text, Compiled: text, CacheHit: res.CacheHit,
		Decision:            "kept_original",
		MeasurementKind:     res.Stats.MeasurementKind,
		MeasurementEncoding: res.Stats.MeasurementEncoding,
		ValidationMethod:    res.Validation.Method,
		ElapsedMs:           res.ElapsedMs,
		Strategy:            res.Strategy,
	}
	if err != nil {
		var validationErr *ValidationError
		var measurementErr *TokenMeasurementError
		if errors.As(err, &measurementErr) {
			compilerCB.RecordSuccess()
			entry.Reason = "目标文本计数不可用，已保留原文"
		} else if errors.As(err, &validationErr) && validationErr.Validation.Status == "failed" {
			// A rejected candidate proves the compiler is reachable. Release any
			// half-open probe rather than leaving the circuit permanently busy.
			compilerCB.RecordSuccess()
			proxyMetrics.validationRejectedTotal.Add(1)
			entry.ValidationMethod = validationErr.Validation.Method
			entry.Reason = "候选未通过编译检查，已保留原文"
		} else {
			compilerCB.RecordFailure()
			entry.Reason = "编译或审计服务异常，已保留原文"
		}
		appendProxyLog(entry)
		return text, logID, origTok, origTok
	}

	compilerCB.RecordSuccess()
	if res.Stats.OriginalTokens > 0 {
		origTok = res.Stats.OriginalTokens
	}
	compTok := res.Stats.CompiledTokens
	if compTok <= 0 && res.Compiled != "" {
		compTok = countProxyTokens(res.Compiled, p.TokenEncoding)
	}
	countLabel := "估算 Token"
	if res.Stats.MeasurementKind == "exact" {
		countLabel = res.Stats.MeasurementEncoding + " 文本 Token"
	}
	if strings.TrimSpace(res.Compiled) == "" || res.Stats.CompiledTokens >= res.Stats.OriginalTokens {
		if proxyNegativeCacheTTL > 0 && res.Stats.OriginalTokens > 0 {
			negativeCache.Put(negKey, proxyNegativeCacheTTL)
		}
		entry.Reason = "候选未减少" + countLabel + "，已保留原文"
		appendProxyLog(entry)
		return text, logID, origTok, origTok
	}
	entry.Compiled = res.Compiled
	entry.Ratio = res.Stats.CompressionRatio
	if dryRun {
		entry.Decision = "dry_run_would_adopt"
		entry.Reason = "Dry-Run 观察模式：本次审计通过，且" + countLabel + "更少，实际已原样转发原文"
	} else {
		entry.Decision = "adopted"
		entry.Reason = "本次审计通过，且" + countLabel + "更少"
	}
	if res.Reason != "" {
		entry.Reason += "；" + res.Reason
	}
	appendProxyLog(entry)
	return res.Compiled, logID, origTok, compTok
}

func cacheKeyHasCandidate(cacheKey string) bool {
	cacheMutex.RLock()
	entry, ok := diskCache[cacheKey]
	cacheMutex.RUnlock()
	return ok && entry.Compiled != ""
}

// proxyCachedAdoption 是纯内存快路径：生成缓存命中、且同一策略指纹下的校验
// 结论为 passed 时，直接采用候选，不占信号量、不碰熔断器，也不上报成功探针。
func proxyCachedAdoption(protocol, role, text string, p Profile, dialect Dialect, domains, keywords []string, cacheKey string) (string, string, int, bool) {
	return proxyCachedAdoptionWithOptions(protocol, role, text, p, dialect, domains, keywords, cacheKey, nil, false)
}

func proxyCachedAdoptionWithConfig(protocol, role, text string, p Profile, dialect Dialect, domains, keywords []string, cacheKey string, preloadedCfg *Config) (string, string, int, bool) {
	return proxyCachedAdoptionWithOptions(protocol, role, text, p, dialect, domains, keywords, cacheKey, preloadedCfg, false)
}

func proxyCachedAdoptionWithOptions(protocol, role, text string, p Profile, dialect Dialect, domains, keywords []string, cacheKey string, preloadedCfg *Config, dryRun bool) (string, string, int, bool) {
	startedAt := time.Now()
	if proxyValidationCacheTTL <= 0 {
		return "", "", 0, false
	}
	cacheMutex.RLock()
	entry, ok := diskCache[cacheKey]
	cacheMutex.RUnlock()
	if !ok || entry.Compiled == "" {
		return "", "", 0, false
	}
	if len(babelStructureIssues(text, entry.Compiled)) > 0 {
		return "", "", 0, false
	}

	var cfg Config
	if preloadedCfg != nil {
		cfg = *preloadedCfg
	} else {
		cfg = loadConfig()
	}
	reader := p
	if p.ValidationMode == "blind" {
		resolved, err := resolveReaderProfile(cfg, p)
		if err != nil {
			return "", "", 0, false
		}
		reader = resolved
	}
	auditor, err := resolveAuditProfile(cfg, p, "")
	if err != nil {
		return "", "", 0, false
	}
	lookup := CompileReq{Text: text, RequiredKeywords: keywords}
	if _, cached := validationCache.Get(makeValidationCacheKey(lookup, p.ValidationMode, auditor, reader, entry.Compiled)); !cached {
		return "", "", 0, false
	}

	before, err := measureTokens(text, p.TokenEncoding)
	if err != nil {
		return "", "", 0, false
	}
	after, err := measureTokens(entry.Compiled, p.TokenEncoding)
	if err != nil || after.Tokens >= before.Tokens {
		return "", "", 0, false
	}
	now := time.Now().Unix()
	if now-entry.LastAccess >= 30 {
		updated := false
		cacheMutex.Lock()
		if current, exists := diskCache[cacheKey]; exists && current.Compiled != "" && now-current.LastAccess >= 30 {
			current.LastAccess = now
			diskCache[cacheKey] = current
			updated = true
		}
		cacheMutex.Unlock()
		if updated {
			scheduleDiskCacheSave()
		}
	}
	compTok := after.Tokens
	label := "估算"
	if before.Kind == "exact" {
		label = "所选编码精确计数: " + before.Encoding
	}
	percent := 0.0
	if before.Tokens > 0 {
		percent = (1.0 - float64(after.Tokens)/float64(before.Tokens)) * 100
	}
	proxyMetrics.fastPathHitTotal.Add(1)
	proxyMetrics.cacheHitTotal.Add(1)
	logID := fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1))
	decision := "adopted"
	reason := "生成缓存与校验缓存双命中，直接采用"
	if dryRun {
		decision = "dry_run_would_adopt"
		reason = "Dry-Run 观察模式：生成与校验缓存双命中，已测算可省 Token，实际已原样转发原文"
	}
	appendProxyLog(ProxyLog{
		ID: logID, Timestamp: time.Now().Format("15:04:05"),
		Protocol: protocol, Dialect: dialect.Name, Domains: domains, Role: role,
		Original: text, Compiled: entry.Compiled, CacheHit: true,
		Decision:            decision,
		Reason:              reason,
		Ratio:               fmt.Sprintf("文本 Token（%s）%d→%d (减少%.1f%%)", label, before.Tokens, after.Tokens, percent),
		MeasurementKind:     before.Kind,
		MeasurementEncoding: before.Encoding,
		ValidationMethod:    "cached",
		ElapsedMs:           time.Since(startedAt).Milliseconds(),
		Strategy:            "cached",
	})
	return entry.Compiled, logID, compTok, true
}

// proxyTextBlock 是一个待编译文本槽位。apply 在全部并发结果就绪后才执行，
// 因此所有对请求 payload 的写入都发生在同一 goroutine，不存在并发写 map。
type proxyTextBlock struct {
	role        string
	text        string
	reqKeywords []string
	apply       func(string)
	localOnly   bool
}

type proxyBlockResult struct {
	compiled      string
	logID         string
	origTok       int
	compTok       int
	toolCompacted bool
}

type proxyRoleSaving struct {
	role  string
	orig  int
	saved int
}

type proxyBlockDedupKey struct {
	localOnly bool
	kwKey     string
	text      string
}

func runProxyBlockTranslations(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, dryRun bool) ([]proxyBlockResult, bool) {
	results := make([]proxyBlockResult, len(blocks))
	if ctx != nil && ctx.Err() != nil {
		return results, false
	}
	translateOne := func(b proxyTextBlock) proxyBlockResult {
		if ctx != nil && ctx.Err() != nil {
			return proxyBlockResult{compiled: b.text}
		}
		if b.localOnly {
			comp, id, oTok, cTok, compacted := translateToolResultBlock(ctx, protocol, b.role, b.text, p, dialect, domains, b.reqKeywords, dryRun)
			return proxyBlockResult{compiled: comp, logID: id, origTok: oTok, compTok: cTok, toolCompacted: compacted}
		}
		comp, id, oTok, cTok := translateMessageBlockWithOptions(ctx, protocol, b.role, b.text, p, dialect, b.reqKeywords, domains, preloadedCfg, dryRun)
		return proxyBlockResult{compiled: comp, logID: id, origTok: oTok, compTok: cTok}
	}
	if len(blocks) == 1 {
		results[0] = translateOne(blocks[0])
		return results, ctx == nil || ctx.Err() == nil
	}
	workers := proxyBlockConcurrency
	if workers <= 0 {
		workers = 1
	}
	if workers > len(blocks) {
		workers = len(blocks)
	}
	var nextIdx atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				if ctx != nil && ctx.Err() != nil {
					return
				}
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(blocks) {
					return
				}
				results[idx] = translateOne(blocks[idx])
			}
		}()
	}
	wg.Wait()
	if ctx != nil && ctx.Err() != nil {
		return results, false
	}
	// Ensure any unclaimed blocks preserve original text cleanly.
	for i := range blocks {
		if results[i].compiled == "" && blocks[i].text != "" {
			results[i].compiled = blocks[i].text
		}
	}
	return results, true
}

func compileProxyBlocks(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, logIDs *[]string, estOrig, estComp *int) bool {
	mutated, _, _ := compileProxyBlocksWithOptions(ctx, protocol, blocks, p, dialect, domains, nil, logIDs, estOrig, estComp, false, nil)
	return mutated
}

func compileProxyBlocksWithConfig(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, logIDs *[]string, estOrig, estComp *int) bool {
	mutated, _, _ := compileProxyBlocksWithOptions(ctx, protocol, blocks, p, dialect, domains, preloadedCfg, logIDs, estOrig, estComp, false, nil)
	return mutated
}

func compileProxyBlocksWithOptions(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, logIDs *[]string, estOrig, estComp *int, dryRun bool, pendingRoleSavings *[]proxyRoleSaving) (bool, int, int) {
	mutated, origTokens, savedTokens, _ := compileProxyBlocksWithDeferredStats(ctx, protocol, blocks, p, dialect, domains, preloadedCfg, logIDs, estOrig, estComp, dryRun, pendingRoleSavings)
	return mutated, origTokens, savedTokens
}

// compileProxyBlocksWithDeferredStats 把一次请求里的文本块做有界并行编译，然后按原顺序写回。
// 启用代理缓存或预热时先对相同文本做请求内去重，避免重复校验与绕过预热频次阈值。
// 若编译预算在完成前耗尽，直接放弃本次暂存结果回退原文，不污染请求体。
// 当传入 pendingRoleSavings 时，角色节省与工具瘦身计数将延后至上游成功返回 2xx 后统一入账。
func compileProxyBlocksWithDeferredStats(ctx context.Context, protocol string, blocks []proxyTextBlock, p Profile, dialect Dialect, domains []string, preloadedCfg *Config, logIDs *[]string, estOrig, estComp *int, dryRun bool, pendingRoleSavings *[]proxyRoleSaving) (bool, int, int, int) {
	if len(blocks) == 0 || (ctx != nil && ctx.Err() != nil) {
		return false, 0, 0, 0
	}
	policy := snapshotProxyPolicy()
	toolCompactedCount := 0
	applyResult := func(b proxyTextBlock, r proxyBlockResult, mutated *bool, origTokens, savedTokens *int) {
		*estOrig += r.origTok
		if dryRun {
			*estComp += r.origTok
		} else {
			*estComp += r.compTok
		}
		if r.compiled != b.text {
			if saved := r.origTok - r.compTok; saved > 0 {
				*origTokens += r.origTok
				*savedTokens += saved
				if !dryRun {
					if r.toolCompacted {
						toolCompactedCount++
					}
					if pendingRoleSavings != nil {
						*pendingRoleSavings = append(*pendingRoleSavings, proxyRoleSaving{role: b.role, orig: r.origTok, saved: saved})
					} else {
						recordProxyRoleSavings(b.role, r.origTok, saved)
					}
				}
			}
			if !dryRun {
				b.apply(r.compiled)
				*mutated = true
			}
		}
	}
	if (proxyValidationCacheTTL > 0 || policy.AsyncWarmup) && len(blocks) > 1 {
		type blockGroup struct {
			rep     proxyTextBlock
			indices []int
		}
		var groups []blockGroup
		groupIdxByKey := make(map[proxyBlockDedupKey]int, len(blocks))
		for i, b := range blocks {
			if ctx != nil && ctx.Err() != nil {
				return false, 0, 0, 0
			}
			var kwKey string
			if len(b.reqKeywords) > 0 {
				kws := append([]string(nil), b.reqKeywords...)
				sort.Strings(kws)
				kwKey = strings.Join(kws, "\x00")
			}
			key := proxyBlockDedupKey{localOnly: b.localOnly, kwKey: kwKey, text: b.text}
			if gIdx, exists := groupIdxByKey[key]; exists {
				if groups[gIdx].rep.role == "user" && b.role != "user" {
					groups[gIdx].rep.role = b.role
				}
				groups[gIdx].indices = append(groups[gIdx].indices, i)
			} else {
				groupIdxByKey[key] = len(groups)
				groups = append(groups, blockGroup{rep: b, indices: []int{i}})
			}
		}
		if len(groups) > 0 && len(groups) < len(blocks) {
			reps := make([]proxyTextBlock, len(groups))
			for i, g := range groups {
				reps[i] = g.rep
			}
			repResults, completed := runProxyBlockTranslations(ctx, protocol, reps, p, dialect, domains, preloadedCfg, dryRun)
			if !completed {
				for _, r := range repResults {
					if r.logID != "" {
						*logIDs = append(*logIDs, r.logID)
					}
				}
				return false, 0, 0, 0
			}
			mutated := false
			origTokens := 0
			savedTokens := 0
			for gIdx, g := range groups {
				r := repResults[gIdx]
				for _, idx := range g.indices {
					applyResult(blocks[idx], r, &mutated, &origTokens, &savedTokens)
				}
				if r.logID != "" {
					*logIDs = append(*logIDs, r.logID)
				}
			}
			return mutated, origTokens, savedTokens, toolCompactedCount
		}
	}
	results, completed := runProxyBlockTranslations(ctx, protocol, blocks, p, dialect, domains, preloadedCfg, dryRun)
	if !completed {
		for _, r := range results {
			if r.logID != "" {
				*logIDs = append(*logIDs, r.logID)
			}
		}
		return false, 0, 0, 0
	}
	mutated := false
	origTokens := 0
	savedTokens := 0
	for i, b := range blocks {
		r := results[i]
		applyResult(b, r, &mutated, &origTokens, &savedTokens)
		if r.logID != "" {
			*logIDs = append(*logIDs, r.logID)
		}
	}
	return mutated, origTokens, savedTokens, toolCompactedCount
}

func extractUsageFromOpenAISSETail(tail string) int {
	lines := strings.Split(tail, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		jsonStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if jsonStr == "" || jsonStr == "[DONE]" {
			continue
		}
		var chunk struct {
			Usage struct {
				PromptTokens int `json:"prompt_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(jsonStr), &chunk) == nil && chunk.Usage.PromptTokens > 0 {
			return chunk.Usage.PromptTokens
		}
	}
	return 0
}

func extractUsageFromAnthropicSSE(buf string) int {
	lines := strings.Split(buf, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		jsonStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if jsonStr == "" {
			continue
		}
		var evt struct {
			Type    string `json:"type"`
			Message struct {
				Usage struct {
					InputTokens              int `json:"input_tokens"`
					CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
					CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(jsonStr), &evt) == nil && evt.Type == "message_start" {
			total := evt.Message.Usage.InputTokens + evt.Message.Usage.CacheCreationInputTokens + evt.Message.Usage.CacheReadInputTokens
			if total > 0 {
				return total
			}
		}
	}
	return 0
}

type proxyCollectOptions struct {
	ctx                     context.Context
	skipCacheControl        bool
	compressDeveloper       bool
	compressToolResults     bool
	toolResultKeepRecent    int
	toolResultKeepRecentSet bool
	tokenEncoding           string
}

func (o proxyCollectOptions) keepRecentTurns() int {
	if !o.toolResultKeepRecentSet {
		return 2
	}
	if o.toolResultKeepRecent < 0 {
		return 0
	}
	return o.toolResultKeepRecent
}

type proxyProtocolAdapter struct {
	protocol           string
	missingAuthMessage string
	hasCallerAuth      func(r *http.Request) bool
	resolveTargetURL   func(r *http.Request, p Profile) (string, error)
	collectBlocks      func(payload map[string]any, opts proxyCollectOptions, blocks *[]proxyTextBlock, estOrig, estComp *int)
	prepareHeaders     func(dst, src http.Header)
	extractUsage       func(respBytes []byte) proxyUpstreamUsage
	newSSESampler      func() *sseUsageSampler
}

func resolveUpstreamBase(r *http.Request, protocol string, p Profile) string {
	if hdr := strings.TrimSpace(r.Header.Get("X-Upstream-BaseURL")); hdr != "" {
		return hdr
	}
	switch protocol {
	case "openai":
		if u := strings.TrimSpace(p.UpstreamOpenAI); u != "" {
			return u
		}
	case "anthropic":
		if u := strings.TrimSpace(p.UpstreamAnthropic); u != "" {
			return u
		}
	case "gemini":
		if u := strings.TrimSpace(p.UpstreamGemini); u != "" {
			return u
		}
	}
	return strings.TrimSpace(p.UpstreamURL)
}

func resolveRequestCompileBudget(r *http.Request) time.Duration {
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Compile-Budget")); raw != "" {
		return parseProxyDuration(raw)
	}
	return snapshotProxyPolicy().CompileBudget
}

func resolveRequestSkipCacheControl(r *http.Request) bool {
	defaultSkip := snapshotProxyPolicy().SkipCacheControl
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Skip-Cache-Control")); raw != "" {
		return parseProxyBool(raw, defaultSkip)
	}
	return defaultSkip
}

func resolveRequestCompressDeveloper(r *http.Request) bool {
	defaultCompress := snapshotProxyPolicy().CompressDeveloper
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Compress-Developer")); raw != "" {
		return parseProxyBool(raw, defaultCompress)
	}
	return defaultCompress
}

func resolveRequestCompressToolResults(r *http.Request) bool {
	defaultCompress := snapshotProxyPolicy().CompressToolResults
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Compress-Tool-Results")); raw != "" {
		return parseProxyBool(raw, defaultCompress)
	}
	return defaultCompress
}

func resolveRequestDryRun(r *http.Request) bool {
	defaultDryRun := snapshotProxyPolicy().DryRun
	if raw := strings.TrimSpace(r.Header.Get("X-Babel-Dry-Run")); raw != "" {
		return parseProxyBool(raw, defaultDryRun)
	}
	return defaultDryRun
}

func isProxyBypassRequested(r *http.Request) bool {
	return parseProxyBool(r.Header.Get("X-Babel-Bypass"), false)
}

func handleStructuredProxy(w http.ResponseWriter, r *http.Request, adapter proxyProtocolAdapter) {
	reqStartedAt := time.Now()
	proxyMetrics.requestsTotal.Add(1)
	if r.Method != http.MethodPost {
		writeProxyError(w, adapter.protocol, http.StatusMethodNotAllowed, "invalid_request_error", "Method Not Allowed")
		return
	}
	// Reject unauthenticated requests before reading or JSON-decoding the body.
	if !adapter.hasCallerAuth(r) {
		writeProxyError(w, adapter.protocol, http.StatusUnauthorized, "authentication_error", adapter.missingAuthMessage)
		return
	}

	forwardDirect := func(status string, body io.Reader, contentLength int64) {
		cfg := loadConfig()
		p, err := resolveProxyProfile(r, cfg)
		if err != nil {
			writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		targetURL, err := adapter.resolveTargetURL(r, p)
		if err != nil {
			writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		if isProxySelfTarget(r, targetURL) {
			writeProxyError(w, adapter.protocol, http.StatusLoopDetected, "invalid_request_error", "代理上游地址指向当前 Babel 自身监听地址，已拒绝循环转发")
			return
		}
		if status == "bypass" {
			proxyMetrics.bypassTotal.Add(1)
		} else {
			proxyMetrics.oversizeTotal.Add(1)
		}
		var extra func(http.Header)
		if adapter.protocol == "anthropic" {
			extra = func(h http.Header) {
				if h.Get("anthropic-version") == "" {
					h.Set("anthropic-version", "2023-06-01")
				}
			}
		}
		upstreamStatus := streamPassthroughBodyWithStatus(w, r, adapter.protocol, targetURL, status, body, contentLength, extra)
		termStatus := status
		if upstreamStatus < 200 || upstreamStatus >= 300 {
			termStatus = "upstream_error"
		}
		emitProxyTerminalLog(adapter.protocol, termStatus, 0, 0, 0, 0, upstreamStatus, time.Since(reqStartedAt).Milliseconds())
	}

	compileLimit := proxyMaxCompileBodyLimit()
	if isProxyBypassRequested(r) {
		forwardDirect("bypass", r.Body, r.ContentLength)
		return
	}
	if r.ContentLength > compileLimit {
		forwardDirect("oversize", r.Body, r.ContentLength)
		return
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, compileLimit+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProxyError(w, adapter.protocol, http.StatusRequestEntityTooLarge, "invalid_request_error", fmt.Sprintf("请求正文超过 %d 字节上限", maxErr.Limit))
			return
		}
		writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", "读取请求失败")
		return
	}
	if int64(len(rawBody)) > compileLimit {
		// Chunked or unknown-length body exceeded compileLimit: stream the already-read
		// prefix plus the remaining request body directly upstream without buffering all of it.
		forwardDirect("oversize", io.MultiReader(bytes.NewReader(rawBody), r.Body), -1)
		return
	}

	payload, err := decodeProxyPayload(rawBody)
	if err != nil {
		writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", "无效的 JSON 请求体")
		return
	}

	cfg := loadConfig()
	p, err := resolveProxyProfile(r, cfg)
	if err != nil {
		writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	dialect, domains, err := resolveProxyDialect(r)
	if err != nil {
		writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	// Validate the final destination before any generation or audit request.
	targetURL, err := adapter.resolveTargetURL(r, p)
	if err != nil {
		writeProxyError(w, adapter.protocol, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if isProxySelfTarget(r, targetURL) {
		writeProxyError(w, adapter.protocol, http.StatusLoopDetected, "invalid_request_error", "代理上游地址指向当前 Babel 自身监听地址，已拒绝循环转发")
		return
	}

	var (
		logIDs       []string
		estOrigTotal int
		estCompTotal int
		blocks       []proxyTextBlock
	)
	skipCache := resolveRequestSkipCacheControl(r)
	policy := snapshotProxyPolicy()
	dryRun := resolveRequestDryRun(r)
	compileStart := time.Now()
	compileCtx := r.Context()
	var cancelCompile context.CancelFunc
	if budget := resolveRequestCompileBudget(r); budget > 0 {
		compileCtx, cancelCompile = context.WithTimeout(r.Context(), budget)
	}
	adapter.collectBlocks(payload, proxyCollectOptions{
		ctx:                     compileCtx,
		skipCacheControl:        skipCache,
		compressDeveloper:       resolveRequestCompressDeveloper(r),
		compressToolResults:     resolveRequestCompressToolResults(r),
		toolResultKeepRecent:    policy.ToolResultKeepRecent,
		toolResultKeepRecentSet: true,
		tokenEncoding:           p.TokenEncoding,
	}, &blocks, &estOrigTotal, &estCompTotal)

	var pendingRoleSavings []proxyRoleSaving
	mutated, origTokens, savedTokens, pendingToolCompacted := compileProxyBlocksWithDeferredStats(compileCtx, adapter.protocol, blocks, p, dialect, domains, &cfg, &logIDs, &estOrigTotal, &estCompTotal, dryRun, &pendingRoleSavings)
	if policy.LocalFastPath && compileCtx.Err() == nil {
		if !dryRun {
			if schemaOrig, schemaSaved, ok := compactUnprotectedToolSchemasWithTotals(adapter.protocol, payload, skipCache, p.TokenEncoding); ok && schemaSaved > 0 {
				mutated = true
				origTokens += schemaOrig
				savedTokens += schemaSaved
				estOrigTotal += schemaOrig
				estCompTotal += schemaOrig - schemaSaved
				pendingRoleSavings = append(pendingRoleSavings, proxyRoleSaving{role: "tools", orig: schemaOrig, saved: schemaSaved})
			}
		} else if schemaOrig, schemaSaved := estimateUnprotectedToolSchemasTotals(adapter.protocol, payload, skipCache, p.TokenEncoding); schemaSaved > 0 {
			origTokens += schemaOrig
			savedTokens += schemaSaved
		}
	}
	budgetExceeded := cancelCompile != nil && compileCtx.Err() != nil && r.Context().Err() == nil
	if cancelCompile != nil {
		cancelCompile()
	}
	compileElapsedMS := time.Since(compileStart).Milliseconds()
	if r.Context().Err() != nil {
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcome(logIDs, "canceled", "客户端提前断开，已放弃编译结果")
		}
		return
	}
	if len(blocks) > 0 {
		recordProxyCompileLatency(compileElapsedMS)
	}
	if budgetExceeded {
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcome(logIDs, "budget_timeout", "编译预算耗尽，已回退原文")
			logIDs = nil
		}
		mutated = false
		origTokens = 0
		savedTokens = 0
		pendingToolCompacted = 0
		pendingRoleSavings = nil
	}

	babelStatus := "passthrough"
	switch {
	case dryRun:
		if savedTokens > 0 {
			babelStatus = "dry-run-hit"
		} else {
			babelStatus = "dry-run"
		}
	case budgetExceeded:
		babelStatus = "budget_timeout"
	case mutated:
		babelStatus = "adopted"
	case len(blocks) > 0:
		babelStatus = "fallback"
	}

	isStream, _ := payload["stream"].(bool)
	// Preserve caller-selected streaming options. Compatible providers may reject
	// optional fields; usage is recorded only when it appears in their response.
	// 未替换任何文本时直接复用原始字节，避免对上 MB 的工具输出重新序列化。
	modifiedBody := rawBody
	if mutated && !dryRun {
		if encoded, err := marshalProxyPayload(payload); err == nil {
			modifiedBody = encoded
		}
	}

	proxyReq, err := http.NewRequestWithContext(proxyForwardContext(r), http.MethodPost, targetURL, bytes.NewBuffer(modifiedBody))
	if err != nil {
		writeProxyError(w, adapter.protocol, http.StatusInternalServerError, "api_error", err.Error())
		return
	}
	adapter.prepareHeaders(proxyReq.Header, r.Header)

	resp, err := newProxyForwardHTTPClient().Do(proxyReq)
	if err != nil {
		proxyMetrics.upstreamErrorTotal.Add(1)
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcome(logIDs, "upstream_error", "上游转发失败，未计入有效节省")
		}
		setDiagnosticHeader(w.Header(), "X-Babel-Status", "upstream_error")
		writeProxyError(w, adapter.protocol, http.StatusBadGateway, "api_error", fmt.Sprintf("上游转发失败: %s", sanitizeOutboundError(err).Error()))
		emitProxyTerminalLog(adapter.protocol, "upstream_error", compileElapsedMS, 0, 0, len(blocks), http.StatusBadGateway, time.Since(reqStartedAt).Milliseconds())
		return
	}
	respBody := wrapIdleTimeoutBody(resp.Body, proxyStreamIdleTimeout())
	defer respBody.Close()
	if rejectProxyRedirectForProtocol(w, adapter.protocol, resp) {
		proxyMetrics.upstreamErrorTotal.Add(1)
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcome(logIDs, "upstream_error", fmt.Sprintf("上游重定向 (HTTP %d) 已拒绝，未计入有效节省", resp.StatusCode))
		}
		emitProxyTerminalLog(adapter.protocol, "upstream_error", compileElapsedMS, 0, 0, len(blocks), http.StatusBadGateway, time.Since(reqStartedAt).Milliseconds())
		return
	}

	// Only book realized adopted/protocol/role/tool-compaction savings after upstream
	// returns a non-redirect 2xx response; failed upstream requests must never inflate ROI
	// or claim adopted headers/logs.
	upstreamOK := resp.StatusCode >= 200 && resp.StatusCode < 300
	if !upstreamOK {
		proxyMetrics.upstreamErrorTotal.Add(1)
		babelStatus = "upstream_error"
		if len(logIDs) > 0 {
			markProxyLogsUpstreamOutcome(logIDs, "upstream_error", fmt.Sprintf("上游返回 HTTP %d，未计入有效节省", resp.StatusCode))
		}
	}
	termOrig, termSaved := origTokens, savedTokens
	if !upstreamOK {
		termOrig, termSaved = 0, 0
	}
	defer func(upstreamCode int) {
		emitProxyTerminalLog(adapter.protocol, babelStatus, compileElapsedMS, termOrig, termSaved, len(blocks), upstreamCode, time.Since(reqStartedAt).Milliseconds())
	}(resp.StatusCode)

	protoSaved := 0
	if !dryRun && mutated && upstreamOK && savedTokens > 0 {
		protoSaved = savedTokens
	}
	recordProxyProtocolStats(adapter.protocol, protoSaved)
	if budgetExceeded {
		proxyMetrics.budgetTimeoutTotal.Add(1)
	}
	switch {
	case dryRun:
		proxyMetrics.dryRunTotal.Add(1)
		proxyMetrics.passthroughTotal.Add(1)
		if upstreamOK && savedTokens > 0 {
			proxyMetrics.dryRunWouldAdoptTotal.Add(1)
			proxyMetrics.dryRunOrigTokensTotal.Add(uint64(origTokens))
			proxyMetrics.dryRunPotentialSavedTokensTotal.Add(uint64(savedTokens))
			recordSavingsEvent("dry_run", origTokens, savedTokens, time.Now())
		}
	case mutated && upstreamOK:
		proxyMetrics.adoptedTotal.Add(1)
		if savedTokens > 0 {
			proxyMetrics.adoptedOrigTokensTotal.Add(uint64(origTokens))
			proxyMetrics.adoptedSavedTokensTotal.Add(uint64(savedTokens))
			recordSavingsEvent("proxy", origTokens, savedTokens, time.Now())
		}
		if pendingToolCompacted > 0 {
			proxyMetrics.toolResultCompactedTotal.Add(uint64(pendingToolCompacted))
		}
		for _, rs := range pendingRoleSavings {
			recordProxyRoleSavings(rs.role, rs.orig, rs.saved)
		}
	default:
		proxyMetrics.passthroughTotal.Add(1)
	}

	copyProxyResponseHeaders(w.Header(), resp.Header)
	setDiagnosticHeader(w.Header(), "X-Babel-Status", babelStatus)
	setDiagnosticHeader(w.Header(), "X-Babel-Compile-Ms", fmt.Sprintf("%d", compileElapsedMS))
	if upstreamOK {
		if dryRun && savedTokens > 0 {
			setDiagnosticHeader(w.Header(), "X-Babel-Dry-Run-Saved-Tokens", strconv.Itoa(savedTokens))
		} else if !dryRun && mutated && savedTokens > 0 {
			setDiagnosticHeader(w.Header(), "X-Babel-Original-Tokens", strconv.Itoa(origTokens))
			setDiagnosticHeader(w.Header(), "X-Babel-Saved-Tokens", strconv.Itoa(savedTokens))
		}
	}
	w.WriteHeader(resp.StatusCode)

	hasEncodedBody := strings.TrimSpace(resp.Header.Get("Content-Encoding")) != ""
	useSSE := isEventStreamResponse(resp) || (isStream && resp.StatusCode >= 200 && resp.StatusCode < 300)
	if !useSSE {
		writeTimeout := proxyStreamWriteTimeout()
		if hasEncodedBody || resp.ContentLength > maxProxyUsageCaptureBytes {
			if copyErr := copyProxyBodyWithWriteDeadline(w, respBody, nil, writeTimeout); copyErr != nil && r.Context().Err() == nil {
				panic(http.ErrAbortHandler)
			}
			return
		}
		respBytes, copyErr := forwardProxyResponseBodyWithWriteDeadline(w, respBody, writeTimeout)
		if copyErr != nil {
			if r.Context().Err() == nil {
				panic(http.ErrAbortHandler)
			}
			return
		}
		if realUsage := adapter.extractUsage(respBytes); realUsage.PromptTokens > 0 {
			applyUpstreamUsageDetails(logIDs, estOrigTotal, estCompTotal, realUsage)
		}
		return
	}

	pw := newProxyDeadlineWriter(w, proxyStreamWriteTimeout())
	if err := pw.WriteAndFlush(nil); err != nil {
		return
	}
	bufPtr := proxyStreamBufPool.Get().(*[]byte)
	defer proxyStreamBufPool.Put(bufPtr)
	buf := *bufPtr
	var sampler *sseUsageSampler
	if !hasEncodedBody {
		sampler = adapter.newSSESampler()
	}
	for {
		n, readErr := respBody.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if writeErr := pw.WriteAndFlush(chunk); writeErr != nil {
				return
			}
			if sampler != nil {
				sampler.Write(chunk)
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) && r.Context().Err() == nil {
				panic(http.ErrAbortHandler)
			}
			break
		}
	}

	if sampler != nil {
		if realUsage := sampler.Usage(); realUsage.PromptTokens > 0 {
			applyUpstreamUsageDetails(logIDs, estOrigTotal, estCompTotal, realUsage)
		}
	}
}

const maxProxyUsageCaptureBytes = 1 << 20

type proxyUsageCapture struct {
	data     []byte
	exceeded bool
}

func (capture *proxyUsageCapture) Write(p []byte) (int, error) {
	n := len(p)
	if capture.exceeded {
		return n, nil
	}
	if n > maxProxyUsageCaptureBytes-len(capture.data) {
		capture.data = nil
		capture.exceeded = true
		return n, nil
	}
	needed := len(capture.data) + n
	if needed > cap(capture.data) {
		capacity := 2 * cap(capture.data)
		if capacity < needed {
			capacity = needed
		}
		if capacity > maxProxyUsageCaptureBytes {
			capacity = maxProxyUsageCaptureBytes
		}
		grown := make([]byte, len(capture.data), capacity)
		copy(grown, capture.data)
		capture.data = grown
	}
	capture.data = append(capture.data, p...)
	return n, nil
}

// Response bytes always flow to the caller; the optional usage copy is bounded.
// Once a response exceeds the limit, discard its capture instead of truncating
// the response or interpreting a partial JSON document as complete usage.
func forwardProxyResponseBody(dst io.Writer, src io.Reader) ([]byte, error) {
	capture := &proxyUsageCapture{}
	if _, err := io.Copy(io.MultiWriter(dst, capture), src); err != nil {
		return nil, err
	}
	return capture.data, nil
}

func forwardProxyResponseBodyWithWriteDeadline(w http.ResponseWriter, src io.Reader, writeTimeout time.Duration) ([]byte, error) {
	capture := &proxyUsageCapture{}
	if err := copyProxyBodyWithWriteDeadline(w, src, capture, writeTimeout); err != nil {
		return nil, err
	}
	return capture.data, nil
}

func rejectProxyRedirect(w http.ResponseWriter, resp *http.Response) bool {
	return rejectProxyRedirectForProtocol(w, "openai", resp)
}

func rejectProxyRedirectForProtocol(w http.ResponseWriter, protocol string, resp *http.Response) bool {
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return false
	}
	// Relaying Location would let an auto-following SDK perform the same unsafe
	// replay. Report the error without that header or the provider's response body.
	setDiagnosticHeader(w.Header(), "X-Babel-Status", "upstream_error")
	writeProxyError(w, protocol, http.StatusBadGateway, "api_error", fmt.Sprintf("上游重定向已拒绝 (HTTP %d)，请直接配置最终请求地址", resp.StatusCode))
	return true
}
