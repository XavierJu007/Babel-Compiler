package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/XavierJu007/Babel-Compiler/internal/telemetry"
)

// 包级默认保持保守：全部关闭，保证既有单测与 CLI 行为零变化。
// 生产默认值只在 startServer() 中按环境变量补齐。
var (
	proxyPolicyMu                 sync.RWMutex
	proxyDryRun                   bool
	proxyMode                     = telemetry.ProxyModeActive
	proxyPolicyRevision           uint64 = 1
	proxyPolicyOverrideSources           = map[string]string{}
	proxyCLIPolicyOverrides              = map[string]bool{}
	proxyValidationCacheTTL       time.Duration
	proxyNegativeCacheTTL         time.Duration
	proxyCompileBudget            time.Duration
	proxyAsyncWarmup              bool
	proxySkipCacheControl         bool
	proxyCompressDeveloper        bool
	proxyCompressToolResults      bool
	proxyValidationCachePersist   bool
	proxyAutoRepairLiterals       bool
	proxyCompressToolDescriptions bool
	proxySlimToolDescriptions     bool
	proxyAdaptiveBudgetTokens     int
	proxyBypassPrefixCacheGuard   bool
	proxyToolResultDistill        = "off"
	proxyEnableCodeBlockDedup     = true
	proxyMinRunes                 = 35
	proxySkipNonProse             bool
	proxyLocalFastPath            bool
	proxyWarmupWorkers            = defaultProxyMaxConcurrency
	// proxyDefaultDomains 与 proxyToolResultKeepRecent 为包级保守默认（nil / 2），
	// 仅在 startServer / configureProxySpeedDefaults() 启动服务端默认值后默认激活 ["auto"] / 2。
	proxyDefaultDomains       []string
	proxyToolResultKeepRecent = 2
	// proxyWarmupUserMinHits 控制 user 角色文本进入后台异步预热前需被观测到的次数：
	// 包级默认 1 保持单测零变化；服务端生产默认 2，避免一次性 user 提问白烧编译配额与污染 LRU。
	// system 与 tool:* 属于高复用前缀，始终在首次命中即预热；0 表示禁用 user 预热。
	proxyWarmupUserMinHits = 1
)

func normalizeProxyMode(raw string) (telemetry.ProxyMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "active":
		return telemetry.ProxyModeActive, nil
	case "dry_run", "dry-run":
		return telemetry.ProxyModeDryRun, nil
	case "passthrough":
		return telemetry.ProxyModePassthrough, nil
	default:
		return "", fmt.Errorf("无效的代理运行模式: %q（仅支持 active / dry_run / passthrough）", raw)
	}
}

const (
	proxyValidationCacheCapacity = 4096
	proxyNegativeCacheCapacity   = 2000
	proxyWarmupSeenCapacity      = 4096
	proxyWarmupSeenTTL           = 30 * time.Minute
	shadowWarmupQueueSize         = 256
	shadowWarmupTimeout           = 90 * time.Second
	shadowWarmupQueueWaitTimeout  = 45 * time.Second
	shadowWarmupStaleLowWait      = 60 * time.Second
	defaultWarmupInitConcurrency  = 4
	warmupFailCooldown            = 60 * time.Second
	warmupRateLimitCooldown       = 15 * time.Second
	warmupFailCacheCapacity       = 1024
	envProxyEnableCodeBlockDedup  = "BABEL_PROXY_ENABLE_CODE_BLOCK_DEDUP"
	// policySessionPresetInternalKey and policySessionPresetDiskInternalKey store the active
	// runtime/session strategy preset and the disk profile preset observed when it was published,
	// inside proxyPolicyOverrideSources so test isolation (which saves/restores
	// proxyPolicyOverrideSources under proxyPolicyMu) resets them atomically without
	// ever exposing internal keys in public override_sources JSON.
	policySessionPresetInternalKey     = "__session_preset__"
	policySessionPresetDiskInternalKey = "__session_preset_disk__"
)

// parseProxyDuration 接受 "0"/"off" 与 Go duration（10m、30s）。
// 显式写错时按 0 处理（关闭），绝不因为拼写错误悄悄开启一个缓存。
func parseProxyDuration(raw string) time.Duration {
	raw = strings.TrimSpace(strings.ToLower(raw))
	switch raw {
	case "", "0", "off", "false", "no":
		return 0
	}
	if value, err := time.ParseDuration(raw); err == nil && value > 0 {
		return value
	}
	return 0
}

// parseProxyBool 只认明确的真假写法；无法识别时回退 fallback。
func parseProxyBool(raw string, fallback bool) bool {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

// normalizeToolResultDistillMode 解析历史工具结果蒸馏模式：
// ""/"off"/"0"/"false"/"no" -> "off"（默认保守，不改写结构）
// "epoch"/"batch"/"1"/"true"/"yes"/"on" -> "epoch"（每 4 个历史批次分代固化，兼顾前缀缓存）
// "aggressive"/"always"/"immediate" -> "aggressive"（实时逐轮蒸馏）
func normalizeToolResultDistillMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "off", "0", "false", "no":
		return "off", nil
	case "epoch", "batch", "1", "true", "yes", "on":
		return "epoch", nil
	case "aggressive", "always", "immediate":
		return "aggressive", nil
	default:
		return "", fmt.Errorf("无效的历史工具结果蒸馏模式: %q（仅支持 off / epoch / aggressive）", raw)
	}
}

func parseProxyDefaultDomains(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "off") || strings.EqualFold(trimmed, "none") {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	var explicit []string
	for _, part := range parts {
		name := strings.TrimSpace(part)
		if name == "" {
			return nil, fmt.Errorf("默认领域列表中存在空项: %q", raw)
		}
		if strings.EqualFold(name, "auto") {
			name = "auto"
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
		if name != "auto" {
			explicit = append(explicit, name)
		}
	}
	if len(explicit) > 0 {
		if _, err := resolveDomainPacks(defaultDialectName, explicit); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// configureProxySpeedDefaults 在服务端模式应用生产默认值：
// 环境变量"未设置"才取默认，"显式 =0/=false"必须覆盖默认。
func configureProxySpeedDefaults() {
	var parsedDefaultDomains []string
	if raw, ok := os.LookupEnv("BABEL_PROXY_DOMAINS"); ok {
		if parsed, err := parseProxyDefaultDomains(raw); err == nil {
			parsedDefaultDomains = parsed
		} else {
			parsedDefaultDomains = []string{"auto"}
		}
	} else {
		parsedDefaultDomains = []string{"auto"}
	}

	proxyPolicyMu.Lock()
	defer proxyPolicyMu.Unlock()
	proxyPolicyOverrideSources = map[string]string{}
	proxyCLIPolicyOverrides = map[string]bool{}
	recordSrc := func(field, envName string, fromEnv bool) {
		if fromEnv {
			proxyPolicyOverrideSources[field] = "env:" + envName
		} else {
			proxyPolicyOverrideSources[field] = "default"
		}
	}

	_, domainsFromEnv := os.LookupEnv("BABEL_PROXY_DOMAINS")
	proxyDefaultDomains = parsedDefaultDomains
	recordSrc("default_domains", "BABEL_PROXY_DOMAINS", domainsFromEnv)
	if raw, ok := os.LookupEnv("BABEL_PROXY_TOOL_RESULT_KEEP_RECENT"); ok {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && value >= 0 && value <= 20 {
			proxyToolResultKeepRecent = value
		} else {
			proxyToolResultKeepRecent = 2
		}
		recordSrc("tool_result_keep_recent", "BABEL_PROXY_TOOL_RESULT_KEEP_RECENT", true)
	} else {
		proxyToolResultKeepRecent = 2
		recordSrc("tool_result_keep_recent", "", false)
	}

	if raw, ok := os.LookupEnv("BABEL_PROXY_DRY_RUN"); ok {
		proxyDryRun = parseProxyBool(raw, false)
		recordSrc("proxy_mode", "BABEL_PROXY_DRY_RUN", true)
	} else {
		proxyDryRun = false
		recordSrc("proxy_mode", "", false)
	}
	if proxyDryRun {
		proxyMode = telemetry.ProxyModeDryRun
	} else {
		proxyMode = telemetry.ProxyModeActive
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_VALIDATION_CACHE_TTL"); ok {
		proxyValidationCacheTTL = parseProxyDuration(raw)
	} else {
		proxyValidationCacheTTL = 10 * time.Minute
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_NEGATIVE_CACHE_TTL"); ok {
		proxyNegativeCacheTTL = parseProxyDuration(raw)
	} else {
		proxyNegativeCacheTTL = 10 * time.Minute
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_ASYNC_WARMUP"); ok {
		proxyAsyncWarmup = parseProxyBool(raw, false)
		recordSrc("async_warmup", "BABEL_PROXY_ASYNC_WARMUP", true)
	} else {
		proxyAsyncWarmup = true
		recordSrc("async_warmup", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_MIN_RUNES"); ok {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && value > 0 {
			proxyMinRunes = value
		} else {
			proxyMinRunes = 35
		}
		recordSrc("min_runes", "BABEL_PROXY_MIN_RUNES", true)
	} else {
		proxyMinRunes = 150
		recordSrc("min_runes", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_SKIP_NON_PROSE"); ok {
		proxySkipNonProse = parseProxyBool(raw, false)
		recordSrc("skip_non_prose", "BABEL_PROXY_SKIP_NON_PROSE", true)
	} else {
		proxySkipNonProse = true
		recordSrc("skip_non_prose", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_LOCAL_FAST"); ok {
		proxyLocalFastPath = parseProxyBool(raw, false)
		recordSrc("local_fast_path", "BABEL_PROXY_LOCAL_FAST", true)
	} else {
		proxyLocalFastPath = true
		recordSrc("local_fast_path", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_COMPILE_BUDGET"); ok {
		proxyCompileBudget = parseProxyDuration(raw)
		recordSrc("compile_budget", "BABEL_PROXY_COMPILE_BUDGET", true)
	} else {
		proxyCompileBudget = 5 * time.Second
		recordSrc("compile_budget", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_SKIP_CACHE_CONTROL"); ok {
		proxySkipCacheControl = parseProxyBool(raw, true)
		recordSrc("skip_cache_control", "BABEL_PROXY_SKIP_CACHE_CONTROL", true)
	} else {
		proxySkipCacheControl = true
		recordSrc("skip_cache_control", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_VALIDATION_CACHE_PERSIST"); ok {
		proxyValidationCachePersist = parseProxyBool(raw, true)
	} else {
		proxyValidationCachePersist = true
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_COMPRESS_DEVELOPER"); ok {
		proxyCompressDeveloper = parseProxyBool(raw, false)
		recordSrc("compress_developer", "BABEL_PROXY_COMPRESS_DEVELOPER", true)
	} else {
		proxyCompressDeveloper = false
		recordSrc("compress_developer", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_COMPRESS_TOOL_RESULTS"); ok {
		proxyCompressToolResults = parseProxyBool(raw, true)
		recordSrc("compress_tool_results", "BABEL_PROXY_COMPRESS_TOOL_RESULTS", true)
	} else {
		proxyCompressToolResults = true
		recordSrc("compress_tool_results", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_AUTO_REPAIR_LITERALS"); ok {
		proxyAutoRepairLiterals = parseProxyBool(raw, false)
		recordSrc("auto_repair_literals", "BABEL_PROXY_AUTO_REPAIR_LITERALS", true)
	} else {
		proxyAutoRepairLiterals = false
		recordSrc("auto_repair_literals", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_COMPRESS_TOOL_DESCRIPTIONS"); ok {
		proxyCompressToolDescriptions = parseProxyBool(raw, false)
		recordSrc("compress_tool_descriptions", "BABEL_PROXY_COMPRESS_TOOL_DESCRIPTIONS", true)
	} else {
		proxyCompressToolDescriptions = false
		recordSrc("compress_tool_descriptions", "", false)
	}
	if raw, ok := os.LookupEnv(envProxySlimToolDescriptions); ok {
		proxySlimToolDescriptions = parseProxyBool(raw, false)
		recordSrc("slim_tool_descriptions", envProxySlimToolDescriptions, true)
	} else {
		proxySlimToolDescriptions = false
		recordSrc("slim_tool_descriptions", "", false)
	}
	if raw, ok := os.LookupEnv(envProxyAdaptiveBudgetTokens); ok {
		proxyAdaptiveBudgetTokens = parseAdaptiveBudgetTokensEnv(raw)
		recordSrc("adaptive_budget_tokens", envProxyAdaptiveBudgetTokens, true)
	} else {
		proxyAdaptiveBudgetTokens = 0
		recordSrc("adaptive_budget_tokens", "", false)
	}
	if raw, ok := os.LookupEnv(envProxyBypassPrefixCacheGuard); ok {
		proxyBypassPrefixCacheGuard = parseProxyBool(raw, false)
		recordSrc("bypass_prefix_cache_guard", envProxyBypassPrefixCacheGuard, true)
	} else {
		proxyBypassPrefixCacheGuard = false
		recordSrc("bypass_prefix_cache_guard", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_TOOL_RESULT_DISTILL"); ok {
		if mode, err := normalizeToolResultDistillMode(raw); err == nil {
			proxyToolResultDistill = mode
		} else {
			proxyToolResultDistill = "off"
		}
		recordSrc("tool_result_distill", "BABEL_PROXY_TOOL_RESULT_DISTILL", true)
	} else {
		proxyToolResultDistill = "off"
		recordSrc("tool_result_distill", "", false)
	}
	if raw, ok := os.LookupEnv(envProxyEnableCodeBlockDedup); ok {
		proxyEnableCodeBlockDedup = parseProxyBool(raw, true)
		recordSrc("enable_code_block_dedup", envProxyEnableCodeBlockDedup, true)
	} else {
		proxyEnableCodeBlockDedup = true
		recordSrc("enable_code_block_dedup", "", false)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_WARMUP_USER_MIN_HITS"); ok {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && value >= 0 {
			proxyWarmupUserMinHits = value
		} else {
			proxyWarmupUserMinHits = 2
		}
		recordSrc("warmup_user_min_hits", "BABEL_PROXY_WARMUP_USER_MIN_HITS", true)
	} else {
		proxyWarmupUserMinHits = 2
		recordSrc("warmup_user_min_hits", "", false)
	}
	proxyPolicyRevision++
	// 预热 worker 池上限与全局编译并发上限对齐（默认 16），实际并发度由 AIMD 自适应控制器
	// 在 [1, maxLimit] 之间按延迟/背压动态扩缩，高并发云端或 vLLM 集群可自动跑满，拥塞时平滑收缩。
	maxWarmup := defaultProxyMaxConcurrency
	if proxyCompileSem != nil && cap(proxyCompileSem.slots) > 0 {
		maxWarmup = cap(proxyCompileSem.slots)
	}
	if raw, ok := os.LookupEnv("BABEL_PROXY_WARMUP_WORKERS"); ok {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && value > 0 {
			maxWarmup = clampInt(value, 1, 64)
		}
	}
	proxyWarmupWorkers = maxWarmup
	warmupLimiter.Configure(1, clampInt(defaultWarmupInitConcurrency, 1, maxWarmup), maxWarmup)
}

type proxyPolicySnapshot struct {
	SessionPreset            string
	SessionPresetDisk        string
	DryRun                   bool
	ProxyMode                telemetry.ProxyMode
	SkipCacheControl         bool
	CompressDeveloper        bool
	CompressToolResults      bool
	AutoRepairLiterals       bool
	CompressToolDescriptions bool
	SlimToolDescriptions     bool
	AdaptiveBudgetTokens     int
	BypassPrefixCacheGuard   bool
	ToolResultDistill        string
	EnableCodeBlockDedup     bool
	AsyncWarmup              bool
	SkipNonProse             bool
	LocalFastPath            bool
	CompileBudget            time.Duration
	WarmupUserMinHits        int
	MinRunes                 int
	DefaultDomains           []string
	ToolResultKeepRecent     int
	Revision                 uint64
}

func effectiveCodeBlockDedupLocked() (bool, string) {
	src := strings.TrimSpace(proxyPolicyOverrideSources["enable_code_block_dedup"])
	if src == "cli_flag" || src == "runtime_api" {
		return proxyEnableCodeBlockDedup, src
	}
	if raw, ok := os.LookupEnv(envProxyEnableCodeBlockDedup); ok {
		return parseProxyBool(raw, true), "env:" + envProxyEnableCodeBlockDedup
	}
	if src == "" || src == "default" {
		return true, "default"
	}
	return proxyEnableCodeBlockDedup, src
}

func snapshotCodeBlockDedupPolicy() (enabled bool, source string) {
	proxyPolicyMu.RLock()
	defer proxyPolicyMu.RUnlock()
	return effectiveCodeBlockDedupLocked()
}

func isCodeBlockDedupEnabled() bool {
	enabled, _ := snapshotCodeBlockDedupPolicy()
	return enabled
}

func setCodeBlockDedupPolicy(enabled bool, source string) {
	if strings.TrimSpace(source) == "" {
		source = "runtime_api"
	}
	v, _ := validateProxyPolicyPatch(proxyPolicyPatch{EnableCodeBlockDedup: &enabled})
	publishProxyPolicyAtomically("", sourcedValidatedPatch{patch: v, source: source})
}

func copyPublicOverrideSourcesLocked() map[string]string {
	out := make(map[string]string, len(proxyPolicyOverrideSources)+1)
	for k, v := range proxyPolicyOverrideSources {
		if k == policySessionPresetInternalKey || k == policySessionPresetDiskInternalKey {
			continue
		}
		out[k] = v
	}
	_, cdSrc := effectiveCodeBlockDedupLocked()
	out["enable_code_block_dedup"] = cdSrc
	return out
}

func snapshotProxyPolicyLocked() proxyPolicySnapshot {
	distillMode := proxyToolResultDistill
	if distillMode == "" {
		distillMode = "off"
	}
	mode := proxyMode
	if proxyDryRun && mode != telemetry.ProxyModeDryRun {
		mode = telemetry.ProxyModeDryRun
	} else if !proxyDryRun && mode == telemetry.ProxyModeDryRun {
		mode = telemetry.ProxyModeActive
	}
	if mode == "" {
		mode = telemetry.ProxyModeActive
	}
	cdEnabled, _ := effectiveCodeBlockDedupLocked()
	return proxyPolicySnapshot{
		SessionPreset:            strings.TrimSpace(proxyPolicyOverrideSources[policySessionPresetInternalKey]),
		SessionPresetDisk:        strings.TrimSpace(proxyPolicyOverrideSources[policySessionPresetDiskInternalKey]),
		DryRun:                   mode == telemetry.ProxyModeDryRun,
		ProxyMode:                mode,
		SkipCacheControl:         proxySkipCacheControl,
		CompressDeveloper:        proxyCompressDeveloper,
		CompressToolResults:      proxyCompressToolResults,
		AutoRepairLiterals:       proxyAutoRepairLiterals,
		CompressToolDescriptions: proxyCompressToolDescriptions,
		SlimToolDescriptions:     proxySlimToolDescriptions,
		AdaptiveBudgetTokens:     proxyAdaptiveBudgetTokens,
		BypassPrefixCacheGuard:   proxyBypassPrefixCacheGuard,
		ToolResultDistill:        distillMode,
		EnableCodeBlockDedup:     cdEnabled,
		AsyncWarmup:              proxyAsyncWarmup,
		SkipNonProse:             proxySkipNonProse,
		LocalFastPath:            proxyLocalFastPath,
		CompileBudget:            proxyCompileBudget,
		WarmupUserMinHits:        proxyWarmupUserMinHits,
		MinRunes:                 proxyMinRunes,
		DefaultDomains:           append([]string(nil), proxyDefaultDomains...),
		ToolResultKeepRecent:     proxyToolResultKeepRecent,
		Revision:                 proxyPolicyRevision,
	}
}

func snapshotProxyPolicy() proxyPolicySnapshot {
	proxyPolicyMu.RLock()
	defer proxyPolicyMu.RUnlock()
	return snapshotProxyPolicyLocked()
}

type proxyPolicyPatch struct {
	DryRun                   *bool
	ProxyMode                *string
	SkipCacheControl         *bool
	CompressDeveloper        *bool
	CompressToolResults      *bool
	AutoRepairLiterals       *bool
	CompressToolDescriptions *bool
	SlimToolDescriptions     *bool
	AdaptiveBudgetTokens     *int
	BypassPrefixCacheGuard   *bool
	ToolResultDistill        *string
	EnableCodeBlockDedup     *bool
	AsyncWarmup              *bool
	LocalFastPath            *bool
	CompileBudget            *string
	WarmupUserMinHits        *int
	DefaultDomains           *string
	ToolResultKeepRecent     *int
}

type validatedProxyPolicyPatch struct {
	raw           proxyPolicyPatch
	parsedMode    telemetry.ProxyMode
	hasMode       bool
	parsedBudget  time.Duration
	parsedDomains []string
	parsedDistill string
}

func parseStrictProxyDuration(raw string) (time.Duration, error) {
	trimmed := strings.TrimSpace(strings.ToLower(raw))
	switch trimmed {
	case "", "0", "off", "false", "no":
		return 0, nil
	}
	value, err := time.ParseDuration(trimmed)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("无效的编译预算时长: %q（请使用如 5s、10s 或 off）", raw)
	}
	return value, nil
}

func validateProxyPolicyPatch(patch proxyPolicyPatch) (validatedProxyPolicyPatch, error) {
	v := validatedProxyPolicyPatch{raw: patch}
	if patch.ProxyMode != nil {
		m, err := normalizeProxyMode(*patch.ProxyMode)
		if err != nil {
			return v, err
		}
		v.parsedMode = m
		v.hasMode = true
	} else if patch.DryRun != nil {
		if *patch.DryRun {
			v.parsedMode = telemetry.ProxyModeDryRun
		} else {
			v.parsedMode = telemetry.ProxyModeActive
		}
		v.hasMode = true
	}
	if patch.CompileBudget != nil {
		var err error
		v.parsedBudget, err = parseStrictProxyDuration(*patch.CompileBudget)
		if err != nil {
			return v, err
		}
	}
	if patch.WarmupUserMinHits != nil && *patch.WarmupUserMinHits < 0 {
		return v, fmt.Errorf("user 预热频次阈值不能为负数")
	}
	if patch.ToolResultKeepRecent != nil && (*patch.ToolResultKeepRecent < 0 || *patch.ToolResultKeepRecent > 20) {
		return v, fmt.Errorf("历史工具输出保留轮次须在 0 至 20 之间")
	}
	if patch.AdaptiveBudgetTokens != nil {
		if err := validateAdaptiveBudgetTokens(*patch.AdaptiveBudgetTokens); err != nil {
			return v, err
		}
	}
	if patch.DefaultDomains != nil {
		var err error
		v.parsedDomains, err = parseProxyDefaultDomains(*patch.DefaultDomains)
		if err != nil {
			return v, err
		}
	}
	if patch.ToolResultDistill != nil {
		var err error
		v.parsedDistill, err = normalizeToolResultDistillMode(*patch.ToolResultDistill)
		if err != nil {
			return v, err
		}
	}
	return v, nil
}

type sourcedValidatedPatch struct {
	patch  validatedProxyPolicyPatch
	source string
}

func clearCLIPolicyOverrides() {
	proxyPolicyMu.Lock()
	clear(proxyCLIPolicyOverrides)
	proxyPolicyMu.Unlock()
}

func snapshotCLIPolicyOverrides() map[string]bool {
	proxyPolicyMu.RLock()
	defer proxyPolicyMu.RUnlock()
	out := make(map[string]bool, len(proxyCLIPolicyOverrides))
	for k, v := range proxyCLIPolicyOverrides {
		if v {
			out[k] = true
		}
	}
	return out
}

func applyValidatedPatchLocked(v validatedProxyPolicyPatch, source string) (modeUpdated bool, newMode telemetry.ProxyMode) {
	patch := v.raw
	if proxyPolicyOverrideSources == nil {
		proxyPolicyOverrideSources = map[string]string{}
	}
	if proxyCLIPolicyOverrides == nil {
		proxyCLIPolicyOverrides = map[string]bool{}
	}
	markSrc := func(field string) {
		if source != "" {
			proxyPolicyOverrideSources[field] = source
			if source == "cli_flag" {
				proxyCLIPolicyOverrides[field] = true
			}
		}
	}
	if v.hasMode {
		proxyMode = v.parsedMode
		proxyDryRun = v.parsedMode == telemetry.ProxyModeDryRun
		markSrc("proxy_mode")
		modeUpdated = true
		newMode = v.parsedMode
	}
	if patch.SkipCacheControl != nil {
		proxySkipCacheControl = *patch.SkipCacheControl
		markSrc("skip_cache_control")
	}
	if patch.CompressDeveloper != nil {
		proxyCompressDeveloper = *patch.CompressDeveloper
		markSrc("compress_developer")
	}
	if patch.CompressToolResults != nil {
		proxyCompressToolResults = *patch.CompressToolResults
		markSrc("compress_tool_results")
	}
	if patch.AutoRepairLiterals != nil {
		proxyAutoRepairLiterals = *patch.AutoRepairLiterals
		markSrc("auto_repair_literals")
	}
	if patch.CompressToolDescriptions != nil {
		proxyCompressToolDescriptions = *patch.CompressToolDescriptions
		markSrc("compress_tool_descriptions")
	}
	if patch.SlimToolDescriptions != nil {
		proxySlimToolDescriptions = *patch.SlimToolDescriptions
		markSrc("slim_tool_descriptions")
	}
	if patch.AdaptiveBudgetTokens != nil {
		proxyAdaptiveBudgetTokens = *patch.AdaptiveBudgetTokens
		markSrc("adaptive_budget_tokens")
	}
	if patch.BypassPrefixCacheGuard != nil {
		proxyBypassPrefixCacheGuard = *patch.BypassPrefixCacheGuard
		markSrc("bypass_prefix_cache_guard")
	}
	if patch.ToolResultDistill != nil {
		proxyToolResultDistill = v.parsedDistill
		markSrc("tool_result_distill")
	}
	if patch.EnableCodeBlockDedup != nil {
		proxyEnableCodeBlockDedup = *patch.EnableCodeBlockDedup
		markSrc("enable_code_block_dedup")
	}
	if patch.AsyncWarmup != nil {
		proxyAsyncWarmup = *patch.AsyncWarmup
		markSrc("async_warmup")
	}
	if patch.LocalFastPath != nil {
		proxyLocalFastPath = *patch.LocalFastPath
		markSrc("local_fast_path")
	}
	if patch.CompileBudget != nil {
		proxyCompileBudget = v.parsedBudget
		markSrc("compile_budget")
	}
	if patch.WarmupUserMinHits != nil {
		proxyWarmupUserMinHits = *patch.WarmupUserMinHits
		markSrc("warmup_user_min_hits")
	}
	if patch.DefaultDomains != nil {
		proxyDefaultDomains = v.parsedDomains
		markSrc("default_domains")
	}
	if patch.ToolResultKeepRecent != nil {
		proxyToolResultKeepRecent = *patch.ToolResultKeepRecent
		markSrc("tool_result_keep_recent")
	}
	return modeUpdated, newMode
}

func effectivePolicyDigest(snap proxyPolicySnapshot) string {
	canon := fmt.Sprintf(
		"sc=%t|cd=%t|ct=%t|ar=%t|td=%t|st=%t|ab=%d|bg=%t|distill=%s|cbd=%t|aw=%t|snp=%t|lf=%t|cb=%s|wh=%d|mr=%d|dom=%s|kr=%d",
		snap.SkipCacheControl,
		snap.CompressDeveloper,
		snap.CompressToolResults,
		snap.AutoRepairLiterals,
		snap.CompressToolDescriptions,
		snap.SlimToolDescriptions,
		snap.AdaptiveBudgetTokens,
		snap.BypassPrefixCacheGuard,
		snap.ToolResultDistill,
		snap.EnableCodeBlockDedup,
		snap.AsyncWarmup,
		snap.SkipNonProse,
		snap.LocalFastPath,
		snap.CompileBudget.String(),
		snap.WarmupUserMinHits,
		snap.MinRunes,
		strings.Join(snap.DefaultDomains, ","),
		snap.ToolResultKeepRecent,
	)
	return sha256Hex(canon)[:16]
}

// resetPresetManagedFieldsLocked restores preset-managed fields back to CLI > env > default.
// When onlyPresetSourced is true, only fields currently tagged with a previous "preset:*" source
// are reset (preventing stale fields like compile_budget/auto_repair_literals from leaking across
// preset transitions while preserving explicit runtime_api/env/CLI overrides).
func resetPresetManagedFieldsLocked(onlyPresetSourced bool) {
	if proxyPolicyOverrideSources == nil {
		proxyPolicyOverrideSources = map[string]string{}
	}
	shouldReset := func(field string) bool {
		if proxyCLIPolicyOverrides[field] {
			return false
		}
		if onlyPresetSourced {
			return strings.HasPrefix(strings.TrimSpace(proxyPolicyOverrideSources[field]), "preset:")
		}
		return true
	}
	resetBool := func(field, envName string, defVal bool, dst *bool) {
		if !shouldReset(field) {
			return
		}
		if raw, ok := os.LookupEnv(envName); ok {
			*dst = parseProxyBool(raw, defVal)
			proxyPolicyOverrideSources[field] = "env:" + envName
		} else {
			*dst = defVal
			proxyPolicyOverrideSources[field] = "default"
		}
	}
	resetBool("local_fast_path", "BABEL_PROXY_LOCAL_FAST", true, &proxyLocalFastPath)
	resetBool("async_warmup", "BABEL_PROXY_ASYNC_WARMUP", true, &proxyAsyncWarmup)
	resetBool("skip_cache_control", "BABEL_PROXY_SKIP_CACHE_CONTROL", true, &proxySkipCacheControl)
	resetBool("compress_tool_results", "BABEL_PROXY_COMPRESS_TOOL_RESULTS", true, &proxyCompressToolResults)
	resetBool("auto_repair_literals", "BABEL_PROXY_AUTO_REPAIR_LITERALS", false, &proxyAutoRepairLiterals)
	resetBool("compress_tool_descriptions", "BABEL_PROXY_COMPRESS_TOOL_DESCRIPTIONS", false, &proxyCompressToolDescriptions)
	resetBool("slim_tool_descriptions", envProxySlimToolDescriptions, false, &proxySlimToolDescriptions)
	resetBool("bypass_prefix_cache_guard", envProxyBypassPrefixCacheGuard, false, &proxyBypassPrefixCacheGuard)
	resetBool("enable_code_block_dedup", envProxyEnableCodeBlockDedup, true, &proxyEnableCodeBlockDedup)
	if shouldReset("adaptive_budget_tokens") {
		if raw, ok := os.LookupEnv(envProxyAdaptiveBudgetTokens); ok {
			proxyAdaptiveBudgetTokens = parseAdaptiveBudgetTokensEnv(raw)
			proxyPolicyOverrideSources["adaptive_budget_tokens"] = "env:" + envProxyAdaptiveBudgetTokens
		} else {
			proxyAdaptiveBudgetTokens = 0
			proxyPolicyOverrideSources["adaptive_budget_tokens"] = "default"
		}
	}
	if shouldReset("tool_result_distill") {
		if raw, ok := os.LookupEnv("BABEL_PROXY_TOOL_RESULT_DISTILL"); ok {
			if mode, err := normalizeToolResultDistillMode(raw); err == nil {
				proxyToolResultDistill = mode
			} else {
				proxyToolResultDistill = "off"
			}
			proxyPolicyOverrideSources["tool_result_distill"] = "env:BABEL_PROXY_TOOL_RESULT_DISTILL"
		} else {
			proxyToolResultDistill = "off"
			proxyPolicyOverrideSources["tool_result_distill"] = "default"
		}
	}
	if shouldReset("compile_budget") {
		if raw, ok := os.LookupEnv("BABEL_PROXY_COMPILE_BUDGET"); ok {
			proxyCompileBudget = parseProxyDuration(raw)
			proxyPolicyOverrideSources["compile_budget"] = "env:BABEL_PROXY_COMPILE_BUDGET"
		} else {
			proxyCompileBudget = 5 * time.Second
			proxyPolicyOverrideSources["compile_budget"] = "default"
		}
	}
}

// publishProxyPolicyAtomicallyWithSnapshot resolves and publishes one or more validated patches
// into runtime policy state in a single atomic critical section with a single revision bump (A-P2-04 / R5-P1-01),
// returning the exact published snapshot and override sources for that revision.
func publishProxyPolicyAtomicallyWithSnapshot(preset string, patches ...sourcedValidatedPatch) (proxyPolicySnapshot, map[string]string) {
	var (
		anyModeUpdate bool
		finalMode     telemetry.ProxyMode
		snap          proxyPolicySnapshot
		overrides     map[string]string
	)
	trimmedPreset := strings.TrimSpace(preset)
	var diskPresetSnapshot string
	if trimmedPreset != "" && trimmedPreset != StrategyPresetCompatDefault {
		effProf, _ := resolveEffectiveServerProfile(loadConfig())
		diskPresetSnapshot = resolveConfiguredPreset(effProf.StrategyPreset)
	}
	proxyPolicyMu.Lock()
	if proxyPolicyOverrideSources == nil {
		proxyPolicyOverrideSources = map[string]string{}
	}
	switch {
	case trimmedPreset == StrategyPresetCompatDefault:
		resetPresetManagedFieldsLocked(false)
		delete(proxyPolicyOverrideSources, policySessionPresetInternalKey)
		delete(proxyPolicyOverrideSources, policySessionPresetDiskInternalKey)
	case trimmedPreset != "":
		normP := normalizeStrategyPreset(trimmedPreset)
		if normP != StrategyPresetCustom {
			resetPresetManagedFieldsLocked(true)
		}
		proxyPolicyOverrideSources[policySessionPresetInternalKey] = normP
		proxyPolicyOverrideSources[policySessionPresetDiskInternalKey] = diskPresetSnapshot
	}
	for _, sp := range patches {
		if mUpd, mVal := applyValidatedPatchLocked(sp.patch, sp.source); mUpd {
			anyModeUpdate = true
			finalMode = mVal
		}
	}
	proxyPolicyRevision++
	snap = snapshotProxyPolicyLocked()
	overrides = copyPublicOverrideSourcesLocked()
	proxyPolicyMu.Unlock()

	if anyModeUpdate {
		dryRunLab.SyncMode(finalMode, time.Now())
	}
	labPreset := ""
	switch {
	case trimmedPreset == StrategyPresetCompatDefault:
		labPreset = computeEffectivePreset(StrategyPresetCompatDefault, overrides)
	case trimmedPreset != "":
		labPreset = computeEffectivePreset(snap.SessionPreset, overrides)
	}
	dryRunLab.SyncPresetWithMeta(labPreset, snap.Revision, effectivePolicyDigest(snap))
	return snap, overrides
}

// publishProxyPolicyAtomically resolves and publishes one or more validated patches
// into runtime policy state in a single atomic critical section with a single revision bump (A-P2-04).
func publishProxyPolicyAtomically(preset string, patches ...sourcedValidatedPatch) uint64 {
	snap, _ := publishProxyPolicyAtomicallyWithSnapshot(preset, patches...)
	return snap.Revision
}

func applyValidatedProxyPolicyPatch(v validatedProxyPolicyPatch, source string) {
	publishProxyPolicyAtomically("", sourcedValidatedPatch{patch: v, source: source})
}

func updateProxyPolicyWithSource(patch proxyPolicyPatch, source string) error {
	v, err := validateProxyPolicyPatch(patch)
	if err != nil {
		return err
	}
	applyValidatedProxyPolicyPatch(v, source)
	return nil
}

func updateProxyPolicy(patch proxyPolicyPatch) error {
	return updateProxyPolicyWithSource(patch, "runtime_api")
}

func snapshotProxyPolicyWithOverrides() (proxyPolicySnapshot, map[string]string) {
	proxyPolicyMu.RLock()
	defer proxyPolicyMu.RUnlock()
	snap := snapshotProxyPolicyLocked()
	return snap, copyPublicOverrideSourcesLocked()
}

func proxyPolicyOverrideSourcesSnapshot() (map[string]string, uint64) {
	snap, out := snapshotProxyPolicyWithOverrides()
	return out, snap.Revision
}

// proxySpeedDurationLabel 让关掉的缓存显示为 off，而不是 0s。
func proxySpeedDurationLabel(value time.Duration) string {
	if value <= 0 {
		return "off"
	}
	return value.String()
}

func proxySpeedSummary() map[string]any {
	return proxySpeedSummaryFromSnapshot(snapshotProxyPolicy())
}

func proxySpeedSummaryFromSnapshot(snap proxyPolicySnapshot) map[string]any {
	defaultDomains := snap.DefaultDomains
	if defaultDomains == nil {
		defaultDomains = []string{}
	}
	qDepth, _, _, _, _ := shadowWarmupPQ.Depth()
	return map[string]any{
		"dry_run":                    snap.DryRun,
		"proxy_mode":                 string(snap.ProxyMode),
		"validation_cache_ttl":       proxyValidationCacheTTL.String(),
		"negative_cache_ttl":         proxyNegativeCacheTTL.String(),
		"compile_budget":             proxySpeedDurationLabel(snap.CompileBudget),
		"async_warmup":               snap.AsyncWarmup,
		"skip_cache_control":         snap.SkipCacheControl,
		"validation_cache_persist":   proxyValidationCachePersist,
		"compress_developer":         snap.CompressDeveloper,
		"compress_tool_results":      snap.CompressToolResults,
		"auto_repair_literals":       snap.AutoRepairLiterals,
		"compress_tool_descriptions": snap.CompressToolDescriptions,
		"slim_tool_descriptions":     snap.SlimToolDescriptions,
		"adaptive_budget_tokens":     snap.AdaptiveBudgetTokens,
		"bypass_prefix_cache_guard":  snap.BypassPrefixCacheGuard,
		"tool_result_distill":        snap.ToolResultDistill,
		"enable_code_block_dedup":    snap.EnableCodeBlockDedup,
		"warmup_user_min_hits":       snap.WarmupUserMinHits,
		"min_runes":                  snap.MinRunes,
		"skip_non_prose":             snap.SkipNonProse,
		"local_fast_path":            snap.LocalFastPath,
		"warmup_workers":             proxyWarmupWorkers,
		"warmup_in_flight":           shadowWarmupInFlight.Load(),
		"warmup_queue_depth":         qDepth,
		"warmup_outstanding":         shadowWarmupOutstanding.Load(),
		"default_domains":            defaultDomains,
		"tool_result_keep_recent":    snap.ToolResultKeepRecent,
	}
}

// isNonProsePayload 识别纯 JSON 载荷与整体被单个代码围栏包裹的文本：
// 这类内容编译收益极低，开启 skip_non_prose 后本地直接跳过。
func isNonProsePayload(text string) bool {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) < 2 {
		return false
	}
	if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
		lits := codeLiterals(trimmed)
		if len(lits) == 1 && lits[0].start == 0 && lits[0].end == len(trimmed) {
			return true
		}
	}
	first, last := trimmed[0], trimmed[len(trimmed)-1]
	if (first == '{' && last == '}') || (first == '[' && last == ']') {
		return json.Valid([]byte(trimmed))
	}
	return false
}

// ==================== Shadow 预热（优先级队列 + AIMD 自适应并发 + 溢出/故障转移） ====================

const maxShadowWarmupQueueBytes = 32 * 1024 * 1024

type shadowWarmupJob struct {
	jobID              string
	requestID          string
	clientName         string
	upstreamModel      string
	protocol           string
	role               string
	text               string
	profile            Profile
	fallbackProfile    Profile
	useFallback        bool
	reqOverrides       proxyRequestProfileOverrides
	cfg                *Config
	dialect            Dialect
	keywords           []string
	domains            []string
	cacheKey           string
	autoRepairLiterals bool
	dryRun             bool
	dryRunExperimentID string
	countedOutstanding bool
	reservedBytes      int64
	enqueuedAt         time.Time
}

var warmupJobSeq atomic.Uint64

// warmupPriorityForRole orders high-reuse prefixes ahead of one-off user turns:
// 0 = system/developer (highest), 1 = tool schemas, 2 = user/other.
func warmupPriorityForRole(role string) int {
	lower := strings.ToLower(strings.TrimSpace(role))
	switch {
	case lower == "system" || lower == "developer":
		return 0
	case strings.HasPrefix(lower, "tool"):
		return 1
	default:
		return 2
	}
}

type shadowWarmupPriorityQueue struct {
	mu         sync.Mutex
	cond       *sync.Cond
	buckets    [3][]shadowWarmupJob
	totalItems int
	totalBytes int64
	maxItems   int
	maxBytes   int64
	closed     bool
}

func newShadowWarmupPriorityQueue(maxItems int, maxBytes int64) *shadowWarmupPriorityQueue {
	q := &shadowWarmupPriorityQueue{
		maxItems: maxItems,
		maxBytes: maxBytes,
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *shadowWarmupPriorityQueue) popTierHeadLocked(tier int) shadowWarmupJob {
	job := q.buckets[tier][0]
	q.buckets[tier][0] = shadowWarmupJob{}
	q.buckets[tier] = q.buckets[tier][1:]
	if len(q.buckets[tier]) == 0 {
		q.buckets[tier] = nil
	}
	q.totalItems--
	q.totalBytes -= job.reservedBytes
	if q.totalBytes < 0 {
		q.totalBytes = 0
	}
	return job
}

// Enqueue inserts a warmup job in its priority tier, shedding oldest strictly
// lower-priority jobs first if capacity or byte budget would be exceeded.
func (q *shadowWarmupPriorityQueue) Enqueue(job shadowWarmupJob) (accepted bool, evicted []shadowWarmupJob) {
	prio := warmupPriorityForRole(job.role)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false, nil
	}
	if q.totalItems >= q.maxItems || q.totalBytes+job.reservedBytes > q.maxBytes {
		sheddableItems := 0
		var sheddableBytes int64
		for tier := 2; tier > prio; tier-- {
			sheddableItems += len(q.buckets[tier])
			for i := range q.buckets[tier] {
				sheddableBytes += q.buckets[tier][i].reservedBytes
			}
		}
		if q.totalItems-sheddableItems >= q.maxItems || q.totalBytes-sheddableBytes+job.reservedBytes > q.maxBytes {
			return false, nil
		}
	}
	for q.totalItems >= q.maxItems || q.totalBytes+job.reservedBytes > q.maxBytes {
		shed := false
		for tier := 2; tier > prio; tier-- {
			if len(q.buckets[tier]) > 0 {
				evicted = append(evicted, q.popTierHeadLocked(tier))
				shed = true
				break
			}
		}
		if !shed {
			return false, evicted
		}
	}
	q.buckets[prio] = append(q.buckets[prio], job)
	q.totalItems++
	q.totalBytes += job.reservedBytes
	q.cond.Signal()
	return true, evicted
}

func (q *shadowWarmupPriorityQueue) Pop() shadowWarmupJob {
	job, _ := q.PopOrClose()
	return job
}

func (q *shadowWarmupPriorityQueue) PopOrClose() (shadowWarmupJob, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.totalItems == 0 && !q.closed {
		q.cond.Wait()
	}
	if q.closed {
		return shadowWarmupJob{}, false
	}
	for tier := 0; tier < 3; tier++ {
		if len(q.buckets[tier]) > 0 {
			return q.popTierHeadLocked(tier), true
		}
	}
	return shadowWarmupJob{}, false
}

func (q *shadowWarmupPriorityQueue) Close() {
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

func (q *shadowWarmupPriorityQueue) Reopen() {
	q.mu.Lock()
	q.closed = false
	q.mu.Unlock()
}

func (q *shadowWarmupPriorityQueue) Drain() []shadowWarmupJob {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.totalItems == 0 {
		return nil
	}
	drained := make([]shadowWarmupJob, 0, q.totalItems)
	for tier := 0; tier < 3; tier++ {
		for i := range q.buckets[tier] {
			drained = append(drained, q.buckets[tier][i])
			q.buckets[tier][i] = shadowWarmupJob{}
		}
		q.buckets[tier] = nil
	}
	q.totalItems = 0
	q.totalBytes = 0
	return drained
}

func (q *shadowWarmupPriorityQueue) Depth() (total, high, med, low int, bytes int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.totalItems, len(q.buckets[0]), len(q.buckets[1]), len(q.buckets[2]), q.totalBytes
}

var (
	shadowWarmupMu             sync.Mutex
	shadowWarmupWorkersRunning bool
	shadowWarmupShuttingDown   bool
	shadowWarmupWorkersWG      sync.WaitGroup
	shadowWarmupCtx            context.Context
	shadowWarmupCancel         context.CancelFunc
	shadowWarmupPQ             = newShadowWarmupPriorityQueue(shadowWarmupQueueSize, maxShadowWarmupQueueBytes)
	shadowWarmupFlight         sync.Map
	shadowWarmupPending        sync.WaitGroup
	shadowWarmupInFlight       atomic.Int64
	shadowWarmupOutstanding    atomic.Int64
	warmupLimiter              = newAdaptiveConcurrencyLimiter(1, defaultWarmupInitConcurrency, defaultProxyMaxConcurrency)

	warmupSeenMu    sync.Mutex
	warmupSeenCache = newTTLLRU[string, int](proxyWarmupSeenCapacity)

	warmupFailMu    sync.Mutex
	warmupFailCache = newTTLLRU[string, string](warmupFailCacheCapacity)
)

func proxyAdaptiveConcurrencyStatus() map[string]any {
	st := warmupLimiter.Status()
	total, high, med, low, qBytes := shadowWarmupPQ.Depth()
	st["queue_depth"] = total
	st["queue_high"] = high
	st["queue_medium"] = med
	st["queue_low"] = low
	st["queue_bytes"] = qBytes
	st["shed_total"] = proxyMetrics.warmupShedTotal.Load()
	st["failover_total"] = proxyMetrics.compilerFailoverTotal.Load()
	st["chunk_singleflight_saved"] = proxyMetrics.chunkSingleflightSavedTotal.Load()
	return st
}

func recordWarmupFailureWithTTL(key, reason string, ttl time.Duration) {
	if key == "" {
		return
	}
	if ttl <= 0 {
		ttl = warmupFailCooldown
	}
	msg := sanitizeCircuitError(reason)
	if msg == "" {
		msg = "编译模型调用失败"
	}
	warmupFailMu.Lock()
	warmupFailCache.Put(key, msg, ttl)
	warmupFailMu.Unlock()
}

func recordWarmupFailure(key, reason string) {
	recordWarmupFailureWithTTL(key, reason, warmupFailCooldown)
}

func getWarmupFailureReason(key string) (string, bool) {
	if key == "" {
		return "", false
	}
	warmupFailMu.Lock()
	reason, ok := warmupFailCache.Get(key)
	warmupFailMu.Unlock()
	return reason, ok
}

// warmupValidationFailureKey scopes validation and audit-format cooldown entries by
// validation mode, auditor/reader targets, thinking settings, and required keywords so
// switching X-Babel-Audit-Profile / validation_mode never stays blocked by a stale entry.
func warmupValidationFailureKey(baseKey string, cfg *Config, p Profile, keywords []string) string {
	if baseKey == "" {
		return ""
	}
	var cfgVal Config
	if cfg != nil {
		cfgVal = *cfg
	} else {
		cfgVal = loadConfigHot()
	}
	mode := normalizeValidationMode(p.ValidationMode)
	auditor, err := resolveAuditProfile(cfgVal, p, "")
	if err != nil {
		auditor = effectiveCompilerProfile(p)
	}
	reader := effectiveCompilerProfile(p)
	if mode == "blind" {
		if r, rErr := resolveReaderProfile(cfgVal, p); rErr == nil {
			reader = r
		}
	}
	normKW := append([]string(nil), keywords...)
	sort.Strings(normKW)
	scope := strings.Join([]string{
		mode,
		compilerCBTargetKey(auditor),
		strconv.FormatBool(auditor.DisableThinking),
		normalizeReasoningEffort(auditor.ReasoningEffort),
		compilerCBTargetKey(reader),
		strconv.FormatBool(reader.DisableThinking),
		normalizeReasoningEffort(reader.ReasoningEffort),
		strings.Join(normKW, "\x1f"),
	}, "\x00")
	return baseKey + "\x00val\x00" + sha256Hex(scope)
}

func getWarmupFailureReasonForValidation(baseKey string, cfg *Config, p Profile, keywords []string) (string, bool) {
	if reason, ok := getWarmupFailureReason(baseKey); ok {
		return reason, true
	}
	valKey := warmupValidationFailureKey(baseKey, cfg, p, keywords)
	if valKey != "" && valKey != baseKey {
		return getWarmupFailureReason(valKey)
	}
	return "", false
}

// shouldWarmupBlock implements a frequency admission filter for async warmup:
// high-reuse prefixes (system, tool:*) always warm immediately, while user text
// must be seen at least proxyWarmupUserMinHits times to avoid burning compiler
// quota and evicting useful LRU entries on one-off prompts.
func shouldWarmupBlock(role, cacheKey string) bool {
	if role != "user" {
		return true
	}
	minHits := snapshotProxyPolicy().WarmupUserMinHits
	if minHits <= 0 {
		return false
	}
	if minHits == 1 {
		return true
	}
	warmupSeenMu.Lock()
	defer warmupSeenMu.Unlock()
	hits, _ := warmupSeenCache.Get(cacheKey)
	hits++
	warmupSeenCache.Put(cacheKey, hits, proxyWarmupSeenTTL)
	return hits >= minHits
}

func resetWarmupAdmissionCache() {
	warmupSeenMu.Lock()
	warmupSeenCache.Reset()
	warmupSeenMu.Unlock()
	warmupFailMu.Lock()
	warmupFailCache.Reset()
	warmupFailMu.Unlock()
	warmupLimiter.Reset()
	resetToolResultMemoCache()
}

// warmupStatus 区分「新入队 / 已在预热 / 队列满」：三者都意味着不能同步等待。
type warmupStatus int

const (
	warmupEnqueued warmupStatus = iota
	warmupInFlight
	warmupQueueFull
)

func ensureShadowWarmupWorkersLocked() {
	if shadowWarmupWorkersRunning {
		return
	}
	shadowWarmupPQ.Reopen()
	shadowWarmupCtx, shadowWarmupCancel = context.WithCancel(context.Background())
	shadowWarmupWorkersRunning = true
	workers := proxyWarmupWorkers
	if workers < 1 {
		workers = defaultProxyMaxConcurrency
	}
	ctx := shadowWarmupCtx
	for i := 0; i < workers; i++ {
		shadowWarmupWorkersWG.Add(1)
		go func() {
			defer shadowWarmupWorkersWG.Done()
			for {
				job, ok := shadowWarmupPQ.PopOrClose()
				if !ok {
					return
				}
				shadowWarmupInFlight.Add(1)
				runShadowWarmupContext(ctx, job)
				shadowWarmupInFlight.Add(-1)
			}
		}()
	}
}

// enqueueShadowWarmup 去重后投递后台预热任务；条数或总字节超预算时优先卸载低优先级任务，绝不阻塞请求。
func enqueueShadowWarmup(protocol, role, text string, p Profile, dialect Dialect, keywords, domains []string) warmupStatus {
	return enqueueShadowWarmupWithKeyAndConfig(protocol, role, text, p, nil, dialect, keywords, domains, "")
}

func enqueueShadowWarmupWithKey(protocol, role, text string, p Profile, dialect Dialect, keywords, domains []string, precomputedKey string) warmupStatus {
	return enqueueShadowWarmupWithKeyAndConfig(protocol, role, text, p, nil, dialect, keywords, domains, precomputedKey)
}

func approxShadowWarmupJobBytes(job shadowWarmupJob) int64 {
	total := int64(len(job.protocol) + len(job.role) + len(job.text) + len(job.cacheKey) +
		len(job.dialect.Name) + len(job.dialect.Prompt) + len(job.dialect.Guidance) +
		len(job.profile.Name) + len(job.profile.APIKey) + len(job.profile.BaseURL) + len(job.profile.Model) +
		len(job.profile.UpstreamURL) + len(job.profile.UpstreamOpenAI) + len(job.profile.UpstreamAnthropic) + len(job.profile.UpstreamGemini) +
		len(job.profile.TokenEncoding) + len(job.profile.ValidationMode) + len(job.profile.ReaderProfile) + len(job.profile.AuditProfile) +
		len(job.profile.FallbackProfile) + len(job.profile.ReasoningEffort) + 256)
	for _, kw := range job.keywords {
		total += int64(len(kw)) + 16
	}
	for _, d := range job.domains {
		total += int64(len(d)) + 16
	}
	return total
}

func enqueueShadowWarmupWithKeyAndConfig(protocol, role, text string, p Profile, cfg *Config, dialect Dialect, keywords, domains []string, precomputedKey string) warmupStatus {
	return enqueueShadowWarmupWithOptions(protocol, role, text, p, cfg, dialect, keywords, domains, precomputedKey, snapshotProxyPolicy().AutoRepairLiterals)
}

func enqueueShadowWarmupWithOptions(protocol, role, text string, p Profile, cfg *Config, dialect Dialect, keywords, domains []string, precomputedKey string, autoRepairLiterals bool) warmupStatus {
	return enqueueShadowWarmupWithMode(protocol, role, text, p, cfg, dialect, keywords, domains, precomputedKey, autoRepairLiterals, false)
}

func enqueueShadowWarmupWithMode(protocol, role, text string, p Profile, cfg *Config, dialect Dialect, keywords, domains []string, precomputedKey string, autoRepairLiterals, dryRun bool) warmupStatus {
	return enqueueShadowWarmupWithExperiment(protocol, role, text, p, cfg, dialect, keywords, domains, precomputedKey, autoRepairLiterals, dryRun, "")
}

func enqueueShadowWarmupWithExperiment(protocol, role, text string, p Profile, cfg *Config, dialect Dialect, keywords, domains []string, precomputedKey string, autoRepairLiterals, dryRun bool, dryRunExperimentID string) warmupStatus {
	return enqueueShadowWarmupWithMeta(protocol, role, text, p, cfg, dialect, keywords, domains, precomputedKey, autoRepairLiterals, dryRun, dryRunExperimentID, "", "", "")
}

func enqueueShadowWarmupWithMeta(protocol, role, text string, p Profile, cfg *Config, dialect Dialect, keywords, domains []string, precomputedKey string, autoRepairLiterals, dryRun bool, dryRunExperimentID, requestID, clientName, upstreamModel string) warmupStatus {
	return enqueueShadowWarmupWithTarget(protocol, role, text, p, Profile{}, false, proxyRequestProfileOverrides{}, cfg, dialect, keywords, domains, precomputedKey, autoRepairLiterals, dryRun, dryRunExperimentID, requestID, clientName, upstreamModel)
}

func enqueueShadowWarmupWithTarget(protocol, role, text string, p, fallbackProfile Profile, useFallback bool, reqOverrides proxyRequestProfileOverrides, cfg *Config, dialect Dialect, keywords, domains []string, precomputedKey string, autoRepairLiterals, dryRun bool, dryRunExperimentID, requestID, clientName, upstreamModel string) warmupStatus {
	key := precomputedKey
	if key == "" {
		if useFallback {
			key = makeCacheKey(dialect, fallbackProfile, text)
		} else {
			key = makeCacheKey(dialect, p, text)
		}
	}
	if _, exists := shadowWarmupFlight.LoadOrStore(key, struct{}{}); exists {
		// 同一文本已在预热：调用方必须继续直通，绝不能跌穿到同步编译。
		return warmupInFlight
	}
	now := time.Now()
	job := shadowWarmupJob{
		jobID:              fmt.Sprintf("warmup-%d-%d", now.UnixNano(), warmupJobSeq.Add(1)),
		requestID:          strings.TrimSpace(requestID),
		clientName:         strings.TrimSpace(clientName),
		upstreamModel:      strings.TrimSpace(upstreamModel),
		protocol:           protocol,
		role:               role,
		text:               text,
		profile:            p,
		fallbackProfile:    fallbackProfile,
		useFallback:        useFallback,
		reqOverrides:       reqOverrides,
		cfg:                cfg,
		dialect:            dialect,
		keywords:           keywords,
		domains:            domains,
		cacheKey:           key,
		autoRepairLiterals: autoRepairLiterals,
		dryRun:             dryRun,
		dryRunExperimentID: strings.TrimSpace(dryRunExperimentID),
		countedOutstanding: true,
		enqueuedAt:         now,
	}
	job.reservedBytes = approxShadowWarmupJobBytes(job)
	shadowWarmupMu.Lock()
	if shadowWarmupShuttingDown {
		shadowWarmupMu.Unlock()
		shadowWarmupFlight.Delete(key)
		return warmupQueueFull
	}
	ensureShadowWarmupWorkersLocked()
	shadowWarmupPending.Add(1)
	// R4-P2-11: increment atomic outstanding counter BEFORE enqueue so dequeue->start can never appear transiently 0.
	shadowWarmupOutstanding.Add(1)
	accepted, evicted := shadowWarmupPQ.Enqueue(job)
	shadowWarmupMu.Unlock()
	for _, victim := range evicted {
		shadowWarmupFlight.Delete(victim.cacheKey)
		if victim.countedOutstanding {
			shadowWarmupOutstanding.Add(-1)
		}
		shadowWarmupPending.Done()
		proxyMetrics.warmupShedTotal.Add(1)
	}
	if !accepted {
		shadowWarmupOutstanding.Add(-1)
		shadowWarmupPending.Done()
		shadowWarmupFlight.Delete(key)
		return warmupQueueFull
	}
	return warmupEnqueued
}

func drainShadowWarmup(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		shadowWarmupPending.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func shutdownShadowWarmup() {
	shadowWarmupMu.Lock()
	shadowWarmupShuttingDown = true
	cancel := shadowWarmupCancel
	shadowWarmupPQ.Close()
	drained := shadowWarmupPQ.Drain()
	shadowWarmupMu.Unlock()

	for _, victim := range drained {
		shadowWarmupFlight.Delete(victim.cacheKey)
		if victim.countedOutstanding {
			shadowWarmupOutstanding.Add(-1)
		}
		shadowWarmupPending.Done()
	}
	if cancel != nil {
		cancel()
	}
	shadowWarmupPending.Wait()
	shadowWarmupWorkersWG.Wait()

	shadowWarmupMu.Lock()
	shadowWarmupWorkersRunning = false
	shadowWarmupCtx = nil
	shadowWarmupCancel = nil
	shadowWarmupPQ.Reopen()
	shadowWarmupShuttingDown = false
	shadowWarmupMu.Unlock()
}

func executeWarmupTarget(job shadowWarmupJob, target Profile, cfg *Config, cb *CircuitBreaker, trackLimiter bool) (CompileResp, error, compilerErrorKind, bool) {
	return executeWarmupTargetContext(context.Background(), job, target, cfg, cb, trackLimiter)
}

func executeWarmupTargetContext(ctx context.Context, job shadowWarmupJob, target Profile, cfg *Config, cb *CircuitBreaker, trackLimiter bool) (CompileResp, error, compilerErrorKind, bool) {
	if ctx.Err() != nil {
		return CompileResp{}, ctx.Err(), compilerErrCanceled, false
	}
	targetCBKey := compilerCBTargetKey(target)
	if !cb.CanAdmitTarget(targetCBKey) {
		return CompileResp{}, nil, compilerErrNone, false
	}
	allowed, probeID := cb.AcquireTarget(targetCBKey)
	if !allowed {
		return CompileResp{}, nil, compilerErrNone, false
	}

	// Execution timeout starts AFTER queue/limiter admission so queueing time
	// never eats into the LLM round-trip deadline.
	execCtx, cancel := context.WithTimeout(ctx, shadowWarmupTimeout)
	defer cancel()

	// Tag background async warmup context with explicit origin, job ID, purpose, and primary profile
	// so every LLM call (compiler, fallback, reader, validator) emits an independent ModelCallCompleted
	// event with its actual profile/model pricing snapshot even if the cache entry is never hit later.
	jobID := job.jobID
	if jobID == "" {
		jobID = fmt.Sprintf("warmup-%d-%d", time.Now().UnixNano(), warmupJobSeq.Add(1))
	}
	origin := modelCallOriginLiveProxy
	if job.dryRun {
		origin = modelCallOriginDryRun
	}
	isFallbackTarget := job.useFallback || (target.Name != "" && job.profile.Name != "" && target.Name != job.profile.Name)
	purpose := telemetry.PurposeProxyAsyncWarmup
	if isFallbackTarget {
		purpose = telemetry.PurposeFallbackCompile
	}
	execCtx = withModelCallOrigin(execCtx, origin, job.requestID, jobID)
	if job.clientName != "" || job.upstreamModel != "" {
		execCtx = withModelCallGroup(execCtx, job.clientName, job.upstreamModel)
	}
	if job.dryRunExperimentID != "" {
		execCtx = withDryRunExperimentID(execCtx, job.dryRunExperimentID)
	}
	execCtx = withModelCallPurpose(execCtx, purpose)
	execCtx = withPrimaryProfile(execCtx, job.profile)
	execCtx = withBackgroundWarmupPriority(execCtx)
	wuTracker := &requestUsageTracker{}
	execCtx = withRequestUsageTracker(execCtx, wuTracker)

	targetKey := job.cacheKey
	if job.useFallback {
		if targetKey == "" {
			targetKey = makeCacheKey(job.dialect, target, job.text)
		}
	} else if target.Name != job.profile.Name || target.Model != job.profile.Model || target.BaseURL != job.profile.BaseURL {
		targetKey = makeCacheKey(job.dialect, target, job.text)
	}
	if !job.dryRun {
		warmupEconomics.RecordAttempt()
	}
	disableThinking := target.DisableThinking
	reasoningEffort := target.ReasoningEffort
	pCopy := target
	startedAt := time.Now()
	res, err := doCompileContext(execCtx, CompileReq{
		Profile:               target.Name,
		Text:                  job.text,
		Mode:                  job.dialect.Name,
		Domains:               job.domains,
		StrictGate:            true,
		Strategy:              "deep",
		RequiredKeywords:      job.keywords,
		APIKey:                target.APIKey,
		BaseURL:               target.BaseURL,
		Model:                 target.Model,
		ParallelChunks:        true,
		DisableThinking:       &disableThinking,
		ReasoningEffort:       &reasoningEffort,
		TokenEncoding:         target.TokenEncoding,
		ValidationMode:        target.ValidationMode,
		ReaderProfile:         &target.ReaderProfile,
		AuditProfile:          &target.AuditProfile,
		SkipAuditIfNotShorter: true,
		AutoRepairLiterals:    job.autoRepairLiterals,
		proxyPath:             true,
		preparedDialect:       &job.dialect,
		preparedCacheKey:      targetKey,
		preparedConfig:        cfg,
		preparedProfile:       &pCopy,
	})
	elapsed := time.Since(startedAt)

	if errors.Is(err, errProxyCompileQueueTimeout) {
		if !job.dryRun {
			wuObs := wuTracker.snapshotObservations()
			warmupEconomics.RecordResultWithCost(targetKey, false, int(wuTracker.compilerIn.Load()+wuTracker.compilerOut.Load()+wuTracker.validatorIn.Load()+wuTracker.validatorOut.Load()), wuObs.compilerCostUSD, wuObs.validatorCostUSD)
		}
		cb.ReleaseProbeTarget(targetCBKey, probeID)
		if trackLimiter {
			warmupLimiter.RecordBackpressure(compilerErrTimeout)
		}
		return res, err, compilerErrTimeout, true
	}

	kind := classifyCompilerError(err, execCtx.Err())
	if !job.dryRun {
		wuObs := wuTracker.snapshotObservations()
		invested := int(wuTracker.compilerIn.Load() + wuTracker.compilerOut.Load() + wuTracker.validatorIn.Load() + wuTracker.validatorOut.Load())
		warmupSucceeded := err == nil && res.Validation.Status == "passed" && res.Stats.CompiledTokens > 0 && res.Stats.CompiledTokens < res.Stats.OriginalTokens
		warmupEconomics.RecordResultWithCost(targetKey, warmupSucceeded, invested, wuObs.compilerCostUSD, wuObs.validatorCostUSD)
	}
	storeNegative := func() {
		if res.Stats.OriginalTokens > 0 && res.Stats.CompiledTokens >= res.Stats.OriginalTokens {
			negativeCache.Put(negativeCacheKeyFromCandidateKey(targetKey, target.TokenEncoding), proxyNegativeCacheTTL)
		}
	}

	switch kind {
	case compilerErrNone, compilerErrMeasurement:
		cb.RecordSuccessTarget(targetCBKey)
		if trackLimiter {
			warmupLimiter.RecordSuccess(elapsed)
		}
		if kind == compilerErrNone {
			storeNegative()
		}
	case compilerErrValidation:
		cb.RecordSuccessTarget(targetCBKey)
		if trackLimiter {
			warmupLimiter.RecordSuccess(elapsed)
		}
		storeNegative()
	case compilerErrModelFormat:
		// The audit/reader model responded over HTTP 200 but emitted non-conforming JSON.
		// Treat the backend as reachable so malformed model output never contracts AIMD
		// or opens the outage circuit breaker.
		cb.RecordSuccessTarget(targetCBKey)
	case compilerErrRateLimit:
		// 429 means the backend is alive and throttling concurrency: shrink AIMD window
		// and pace, without tripping the outage circuit breaker.
		cb.ReleaseProbeTarget(targetCBKey, probeID)
		proxyMetrics.compilerRateLimitTotal.Add(1)
		if trackLimiter {
			warmupLimiter.RecordBackpressureWithError(compilerErrRateLimit, err)
		}
	case compilerErrCanceled:
		cb.ReleaseProbeTarget(targetCBKey, probeID)
	case compilerErrTimeout:
		if trackLimiter {
			warmupLimiter.RecordBackpressure(compilerErrTimeout)
		}
		msg := fmt.Sprintf("后台预热超时 (%s，模型 %s 无响应)", shadowWarmupTimeout, strings.TrimSpace(target.Model))
		cb.RecordFailureWithReasonTarget(targetCBKey, msg)
	default:
		if trackLimiter {
			warmupLimiter.RecordBackpressureWithError(kind, err)
		}
		detail := sanitizeCircuitError(err.Error())
		if detail == "" {
			detail = "编译或审计服务异常"
		}
		cb.RecordFailureWithReasonTarget(targetCBKey, detail)
	}
	return res, err, kind, true
}

func runShadowWarmup(job shadowWarmupJob) {
	runShadowWarmupContext(context.Background(), job)
}

func runShadowWarmupContext(ctx context.Context, job shadowWarmupJob) {
	defer func() {
		if job.countedOutstanding {
			shadowWarmupOutstanding.Add(-1)
		}
		shadowWarmupPending.Done()
	}()
	key := job.cacheKey
	if key == "" {
		key = makeCacheKey(job.dialect, job.profile, job.text)
	}
	defer shadowWarmupFlight.Delete(key)

	if ctx.Err() != nil {
		return
	}

	// Shed stale low-priority user jobs if backlog has accumulated.
	if !job.enqueuedAt.IsZero() && warmupPriorityForRole(job.role) >= 2 && time.Since(job.enqueuedAt) > shadowWarmupStaleLowWait {
		if total, _, _, _, _ := shadowWarmupPQ.Depth(); total > 0 {
			proxyMetrics.warmupShedTotal.Add(1)
			return
		}
	}

	var cfgVal Config
	if job.cfg != nil {
		cfgVal = *job.cfg
	} else {
		cfgVal = loadConfig()
	}
	var (
		fbProfile   Profile
		hasFallback bool
	)
	if job.useFallback && (job.fallbackProfile.Name != "" || job.fallbackProfile.BaseURL != "") {
		fbProfile = applyProxyRequestProfileOverrides(job.fallbackProfile, job.reqOverrides)
		hasFallback = isCompilerConfigured(fbProfile)
	} else {
		fbProfile, hasFallback, _ = resolveFallbackProfile(cfgVal, job.profile)
		if hasFallback {
			fbProfile = applyProxyRequestProfileOverrides(fbProfile, job.reqOverrides)
			hasFallback = isCompilerConfigured(fbProfile)
		}
	}
	primaryCBKey := compilerCBTargetKey(job.profile)
	fbCBKey := ""
	fbKey := ""
	if hasFallback {
		fbCBKey = compilerCBTargetKey(fbProfile)
		if job.useFallback && job.cacheKey != "" {
			fbKey = job.cacheKey
		} else {
			fbKey = makeCacheKey(job.dialect, fbProfile, job.text)
		}
	}

	logWarmupNote := func(strategy, reason string) {
		appendProxyLog(ProxyLog{
			ID:        fmt.Sprintf("%d-%d", time.Now().UnixNano(), proxyLogSequence.Add(1)),
			Timestamp: time.Now().Format("15:04:05"),
			Protocol:  job.protocol, Dialect: job.dialect.Name, Domains: job.domains, Role: job.role,
			Original: job.text, Compiled: job.text,
			Decision:         "kept_original",
			Strategy:         strategy,
			ValidationMethod: "none",
			Reason:           reason,
		})
	}

	recordFallbackFailure := func(fbErr error, fbKind compilerErrorKind, triggerReason string) {
		switch fbKind {
		case compilerErrValidation:
			var validationErr *ValidationError
			detail := ""
			if errors.As(fbErr, &validationErr) {
				detail = sanitizeCircuitError(strings.Join(validationErr.Validation.Issues, "; "))
			}
			if detail == "" && fbErr != nil {
				detail = sanitizeCircuitError(fbErr.Error())
			}
			recordWarmupFailure(warmupValidationFailureKey(fbKey, &cfgVal, fbProfile, job.keywords), "备用编译候选未通过语义校验: "+detail)
			logWarmupNote("warmup_rejected", fmt.Sprintf("备用方案 [%s] 预热未通过校验（%s）：%s", fbProfile.Name, triggerReason, detail))
		case compilerErrModelFormat:
			detail := ""
			if fbErr != nil {
				detail = sanitizeCircuitError(fbErr.Error())
			}
			recordWarmupFailure(warmupValidationFailureKey(fbKey, &cfgVal, fbProfile, job.keywords), "审计响应格式异常: "+detail)
			logWarmupNote("audit_format_error", fmt.Sprintf("备用方案 [%s] 审计模型返回非标准 JSON（冷却 60s 保留原文）：%s", fbProfile.Name, detail))
		case compilerErrRateLimit:
			if job.useFallback {
				detail := sanitizeCircuitError(fbErr.Error())
				recordWarmupFailureWithTTL(fbKey, "触发 429 限流，已短暂退避: "+detail, warmupRateLimitCooldown)
				logWarmupNote("warmup_rate_limited", fmt.Sprintf("备用方案 [%s] 后台补校验触发 429 限流：%s", fbProfile.Name, detail))
			}
		case compilerErrTimeout:
			if job.useFallback {
				msg := fmt.Sprintf("后台预热超时 (%s，模型 %s 无响应)", shadowWarmupTimeout, strings.TrimSpace(fbProfile.Model))
				recordWarmupFailure(fbKey, msg)
				logWarmupNote("warmup_failed", msg)
			}
		case compilerErrHardFailure, compilerErrOverloaded:
			if job.useFallback {
				detail := ""
				if fbErr != nil {
					detail = sanitizeCircuitError(fbErr.Error())
				}
				if detail == "" {
					detail = "编译或审计服务异常"
				}
				recordWarmupFailure(fbKey, detail)
				logWarmupNote("warmup_failed", "备用方案后台补校验失败："+detail)
			}
		}
	}

	// Dedicated fallback revalidation job (e.g. Instant mode revalidating a cached fallback candidate):
	// route directly to fallbackCompilerCB & PurposeFallbackCompile without touching primary compilerCB.
	if job.useFallback {
		if !hasFallback || !fallbackCompilerCB.CanAdmitTarget(fbCBKey) {
			return
		}
		_, fbErr, fbKind, ran := executeWarmupTargetContext(ctx, job, fbProfile, &cfgVal, fallbackCompilerCB, false)
		if !ran {
			return
		}
		recordFallbackFailure(fbErr, fbKind, "备用候选异步补校验")
		return
	}

	tryFallback := func(triggerReason string) bool {
		if ctx.Err() != nil || !hasFallback || !fallbackCompilerCB.CanAdmitTarget(fbCBKey) {
			return false
		}
		proxyMetrics.compilerFailoverTotal.Add(1)
		_, fbErr, fbKind, ran := executeWarmupTargetContext(ctx, job, fbProfile, &cfgVal, fallbackCompilerCB, false)
		if !ran {
			return false
		}
		if fbKind == compilerErrNone || fbKind == compilerErrMeasurement || fbKind == compilerErrCanceled {
			return true
		}
		if fbKind == compilerErrValidation || fbKind == compilerErrModelFormat {
			recordFallbackFailure(fbErr, fbKind, triggerReason)
			return true
		}
		return false
	}

	// Route directly to fallback if primary circuit breaker is open/busy.
	if !compilerCB.CanAdmitTarget(primaryCBKey) {
		if tryFallback("主编译熔断") {
			return
		}
		return
	}

	// Non-blocking check against primary AIMD window: if saturated and fallback is
	// healthy, overflow directly to fallback to aggregate multi-backend throughput.
	releaseLimiter, acquired := warmupLimiter.TryAcquire()
	if !acquired {
		if hasFallback && fallbackCompilerCB.CanAdmitTarget(fbCBKey) {
			if tryFallback("主编译高并发溢出分流") {
				return
			}
		}
		waitCtx, cancelWait := context.WithTimeout(ctx, shadowWarmupQueueWaitTimeout)
		releaseLimiter, acquired = warmupLimiter.Acquire(waitCtx)
		cancelWait()
		if !acquired {
			return
		}
	}

	_, err, kind, ran := executeWarmupTargetContext(ctx, job, job.profile, &cfgVal, compilerCB, true)
	releaseLimiter()
	if !ran {
		_ = tryFallback("主编译半开探针在途")
		return
	}

	switch kind {
	case compilerErrNone, compilerErrMeasurement, compilerErrCanceled:
		return
	case compilerErrValidation:
		var validationErr *ValidationError
		detail := ""
		if errors.As(err, &validationErr) {
			detail = sanitizeCircuitError(strings.Join(validationErr.Validation.Issues, "; "))
		}
		if detail == "" && err != nil {
			detail = sanitizeCircuitError(err.Error())
		}
		recordWarmupFailure(warmupValidationFailureKey(key, &cfgVal, job.profile, job.keywords), "候选未通过语义校验: "+detail)
		logWarmupNote("warmup_rejected", "后台预热候选未通过编译检查（暂冷却 60s）："+detail)
	case compilerErrModelFormat:
		detail := ""
		if err != nil {
			detail = sanitizeCircuitError(err.Error())
		}
		recordWarmupFailure(warmupValidationFailureKey(key, &cfgVal, job.profile, job.keywords), "审计响应格式异常: "+detail)
		logWarmupNote("audit_format_error", "审计模型返回非标准 JSON（不影响熔断与并发窗口，冷却 60s 保留原文）："+detail)
	case compilerErrRateLimit:
		if tryFallback("主编译 429 限流") {
			return
		}
		detail := sanitizeCircuitError(err.Error())
		recordWarmupFailureWithTTL(key, "触发 429 限流，AIMD 已自动降并发退避: "+detail, warmupRateLimitCooldown)
		logWarmupNote("warmup_rate_limited", "后台预热触发 429 限流（AIMD 已收缩并发并短暂退避，未拉闸熔断）："+detail)
	case compilerErrTimeout:
		if tryFallback("主编译超时") {
			return
		}
		msg := fmt.Sprintf("后台预热超时 (%s，模型 %s 无响应)", shadowWarmupTimeout, strings.TrimSpace(job.profile.Model))
		recordWarmupFailure(key, msg)
		logWarmupNote("warmup_failed", msg)
	default:
		if tryFallback("主编译异常") {
			return
		}
		detail := ""
		if err != nil {
			detail = sanitizeCircuitError(err.Error())
		}
		if detail == "" {
			detail = "编译或审计服务异常"
		}
		recordWarmupFailure(key, detail)
		logWarmupNote("warmup_failed", "后台预热编译失败："+detail)
	}
}
