package main

import (
	"fmt"
	"os"
	"strings"
)

const (
	StrategyPresetLocalOnly     = "local_only"
	StrategyPresetInstant       = "instant"
	StrategyPresetBalanced      = "balanced"
	StrategyPresetCustom        = "custom"
	StrategyPresetCompatDefault = "compat_default"
)

func resolveConfiguredPreset(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return StrategyPresetCompatDefault
	}
	return normalizeStrategyPreset(raw)
}

type StrategyPresetSpec struct {
	ID          string         `json:"id"`
	Label       string         `json:"label"`
	Description string         `json:"description"`
	Recommended bool           `json:"recommended,omitempty"`
	Policy      map[string]any `json:"policy"`
}

func normalizeStrategyPreset(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "local_only", "local":
		return StrategyPresetLocalOnly
	case "instant", "fast":
		return StrategyPresetInstant
	case "balanced", "default", "":
		return StrategyPresetBalanced
	case "custom":
		return StrategyPresetCustom
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func validateStrategyPreset(raw string) error {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "local_only", "local", "instant", "fast", "balanced", "custom":
		return nil
	default:
		return fmt.Errorf("无效的策略预设: %q（仅支持 local_only / instant / balanced / custom）", raw)
	}
}

func supportedStrategyPresets() []StrategyPresetSpec {
	return []StrategyPresetSpec{
		{
			ID:          StrategyPresetLocalOnly,
			Label:       "仅本地压缩（严格无损）",
			Description: "不调用额外编译模型，关闭有损历史摘要（tool_result_distill=off），仅使用 <1ms 本地确定性无损压实与精确去重。",
			Policy: map[string]any{
				"local_fast_path":            true,
				"async_warmup":               false,
				"skip_cache_control":         true,
				"compress_tool_results":      true,
				"compress_tool_descriptions": false,
				"slim_tool_descriptions":     false,
				"adaptive_budget_tokens":     0,
				"bypass_prefix_cache_guard":  false,
				"tool_result_distill":        "off",
				"enable_code_block_dedup":    true,
			},
		},
		{
			ID:          StrategyPresetInstant,
			Label:       "极速模式",
			Description: "前台不阻塞同步 LLM 编译：复用缓存/本地压缩并后台预热；早期历史工具输出默认分代摘要（epoch，可能省略中间细节，可按需切回 off）。",
			Policy: map[string]any{
				"local_fast_path":            true,
				"async_warmup":               true,
				"skip_cache_control":         true,
				"compress_tool_results":      true,
				"auto_repair_literals":       true,
				"compress_tool_descriptions": false,
				"slim_tool_descriptions":     true,
				"adaptive_budget_tokens":     defaultAdaptiveBudgetTokens,
				"bypass_prefix_cache_guard":  false,
				"tool_result_distill":        "epoch",
				"enable_code_block_dedup":    true,
				"compile_budget":             "250ms",
			},
		},
		{
			ID:          StrategyPresetBalanced,
			Label:       "平衡模式",
			Description: "本地快路径 + 异步预热 + 语义校验与缓存前缀保护；早期历史工具输出默认分代摘要（epoch，保留近期轮次并可能省略更早细节，可按需切回 off）。",
			Recommended: true,
			Policy: map[string]any{
				"local_fast_path":            true,
				"async_warmup":               true,
				"skip_cache_control":         true,
				"compress_tool_results":      true,
				"auto_repair_literals":       true,
				"compress_tool_descriptions": false,
				"slim_tool_descriptions":     true,
				"adaptive_budget_tokens":     defaultAdaptiveBudgetTokens,
				"bypass_prefix_cache_guard":  false,
				"tool_result_distill":        "epoch",
				"enable_code_block_dedup":    true,
				"compile_budget":             "5s",
			},
		},
		{
			ID:          StrategyPresetCustom,
			Label:       "自定义模式",
			Description: "保留所有手动细粒度配置（验证模式、编译预算、蒸馏策略与高级参数）。",
			Policy:      map[string]any{},
		},
	}
}

func buildStrategyPresetPatch(preset string) (proxyPolicyPatch, bool, error) {
	norm := normalizeStrategyPreset(preset)
	if err := validateStrategyPreset(norm); err != nil {
		return proxyPolicyPatch{}, false, err
	}
	boolPtr := func(v bool) *bool { return &v }
	intPtr := func(v int) *int { return &v }
	strPtr := func(v string) *string { return &v }
	switch norm {
	case StrategyPresetLocalOnly:
		return proxyPolicyPatch{
			LocalFastPath:            boolPtr(true),
			AsyncWarmup:              boolPtr(false),
			SkipCacheControl:         boolPtr(true),
			CompressToolResults:      boolPtr(true),
			CompressToolDescriptions: boolPtr(false),
			SlimToolDescriptions:     boolPtr(false),
			AdaptiveBudgetTokens:     intPtr(0),
			BypassPrefixCacheGuard:   boolPtr(false),
			ToolResultDistill:        strPtr("off"),
			EnableCodeBlockDedup:     boolPtr(true),
		}, true, nil
	case StrategyPresetInstant:
		return proxyPolicyPatch{
			LocalFastPath:            boolPtr(true),
			AsyncWarmup:              boolPtr(true),
			SkipCacheControl:         boolPtr(true),
			CompressToolResults:      boolPtr(true),
			AutoRepairLiterals:       boolPtr(true),
			CompressToolDescriptions: boolPtr(false),
			SlimToolDescriptions:     boolPtr(true),
			AdaptiveBudgetTokens:     intPtr(defaultAdaptiveBudgetTokens),
			BypassPrefixCacheGuard:   boolPtr(false),
			ToolResultDistill:        strPtr("epoch"),
			EnableCodeBlockDedup:     boolPtr(true),
			CompileBudget:            strPtr("250ms"),
		}, true, nil
	case StrategyPresetBalanced:
		return proxyPolicyPatch{
			LocalFastPath:            boolPtr(true),
			AsyncWarmup:              boolPtr(true),
			SkipCacheControl:         boolPtr(true),
			CompressToolResults:      boolPtr(true),
			AutoRepairLiterals:       boolPtr(true),
			CompressToolDescriptions: boolPtr(false),
			SlimToolDescriptions:     boolPtr(true),
			AdaptiveBudgetTokens:     intPtr(defaultAdaptiveBudgetTokens),
			BypassPrefixCacheGuard:   boolPtr(false),
			ToolResultDistill:        strPtr("epoch"),
			EnableCodeBlockDedup:     boolPtr(true),
			CompileBudget:            strPtr("5s"),
		}, true, nil
	default:
		return proxyPolicyPatch{}, false, nil
	}
}

// resolveStrategyPresetPatchWithPrecedence builds and validates a strategy preset patch
// using the single unified precedence chain: CLI flags > BABEL_PROXY_* env vars > saved preset > defaults (A-P2-04).
// Used consistently across startup, profile switch, config save, and runtime policy updates.
func resolveStrategyPresetPatchWithPrecedence(preset string) (norm string, validated validatedProxyPolicyPatch, hasPatch bool, err error) {
	norm = normalizeStrategyPreset(preset)
	patch, ok, err := buildStrategyPresetPatch(norm)
	if err != nil {
		return norm, validatedProxyPolicyPatch{}, false, err
	}
	if !ok {
		return norm, validatedProxyPolicyPatch{}, false, nil
	}
	cliOverrides := snapshotCLIPolicyOverrides()
	envOrCLI := func(field, envName string) bool {
		if cliOverrides[field] {
			return true
		}
		_, set := os.LookupEnv(envName)
		return set
	}
	if envOrCLI("local_fast_path", "BABEL_PROXY_LOCAL_FAST") {
		patch.LocalFastPath = nil
	}
	if envOrCLI("async_warmup", "BABEL_PROXY_ASYNC_WARMUP") {
		patch.AsyncWarmup = nil
	}
	if envOrCLI("skip_cache_control", "BABEL_PROXY_SKIP_CACHE_CONTROL") {
		patch.SkipCacheControl = nil
	}
	if envOrCLI("compress_tool_results", "BABEL_PROXY_COMPRESS_TOOL_RESULTS") {
		patch.CompressToolResults = nil
	}
	if envOrCLI("auto_repair_literals", "BABEL_PROXY_AUTO_REPAIR_LITERALS") {
		patch.AutoRepairLiterals = nil
	}
	if envOrCLI("compress_tool_descriptions", "BABEL_PROXY_COMPRESS_TOOL_DESCRIPTIONS") {
		patch.CompressToolDescriptions = nil
	}
	if envOrCLI("slim_tool_descriptions", envProxySlimToolDescriptions) {
		patch.SlimToolDescriptions = nil
	}
	if envOrCLI("adaptive_budget_tokens", envProxyAdaptiveBudgetTokens) {
		patch.AdaptiveBudgetTokens = nil
	}
	if envOrCLI("bypass_prefix_cache_guard", envProxyBypassPrefixCacheGuard) {
		patch.BypassPrefixCacheGuard = nil
	}
	if envOrCLI("tool_result_distill", "BABEL_PROXY_TOOL_RESULT_DISTILL") {
		patch.ToolResultDistill = nil
	}
	if envOrCLI("enable_code_block_dedup", envProxyEnableCodeBlockDedup) {
		patch.EnableCodeBlockDedup = nil
	}
	if envOrCLI("compile_budget", "BABEL_PROXY_COMPILE_BUDGET") {
		patch.CompileBudget = nil
	}
	validated, err = validateProxyPolicyPatch(patch)
	if err != nil {
		return norm, validatedProxyPolicyPatch{}, false, err
	}
	return norm, validated, true, nil
}

func applyStrategyPresetWithPrecedence(preset string) error {
	norm, validated, hasPatch, err := resolveStrategyPresetPatchWithPrecedence(preset)
	if err != nil {
		return err
	}
	if !hasPatch {
		publishProxyPolicyAtomically(norm)
		return nil
	}
	publishProxyPolicyAtomically(norm, sourcedValidatedPatch{
		patch:  validated,
		source: "preset:" + norm,
	})
	return nil
}

func applyStrategyPresetToRuntime(preset string) error {
	return applyStrategyPresetWithPrecedence(preset)
}

// applyStrategyPresetOnStartup applies a saved profile strategy preset using the exact
// same unified precedence resolver (CLI > env > saved preset > defaults) as runtime updates.
func applyStrategyPresetOnStartup(preset string) error {
	return applyStrategyPresetWithPrecedence(preset)
}

// resolveActiveRuntimePreset resolves the authoritative runtime strategy preset
// with precedence: active session preset (set via CLI --preset, startup, or runtime API)
// > profile's persisted StrategyPreset. If the disk profile's StrategyPreset changes
// out-of-band after the session preset was published (e.g. via `babel -save-config`),
// the newly persisted preset takes effect immediately without restart.
func resolveActiveRuntimePreset(policy proxyPolicySnapshot, p Profile) string {
	diskPreset := resolveConfiguredPreset(p.StrategyPreset)
	if sp := strings.TrimSpace(policy.SessionPreset); sp != "" {
		if policy.SessionPresetDisk == "" || policy.SessionPresetDisk == diskPreset {
			return sp
		}
	}
	return diskPreset
}

type runtimePolicySnapshotView struct {
	Policy           proxyPolicySnapshot
	InstanceID       string
	ConfiguredPreset string
	EffectivePreset  string
	EffectivePolicy  map[string]any
	OverrideSources  map[string]string
	Revision         uint64
}

var presetManagedPolicyFields = []string{
	"local_fast_path",
	"async_warmup",
	"skip_cache_control",
	"compress_tool_results",
	"auto_repair_literals",
	"compress_tool_descriptions",
	"slim_tool_descriptions",
	"adaptive_budget_tokens",
	"bypass_prefix_cache_guard",
	"tool_result_distill",
	"enable_code_block_dedup",
	"compile_budget",
}

func computeEffectivePreset(cfgPreset string, overrideSources map[string]string) string {
	if cfgPreset == StrategyPresetCustom {
		return StrategyPresetCustom
	}
	seenPreset := ""
	for _, field := range presetManagedPolicyFields {
		src := strings.TrimSpace(overrideSources[field])
		if src == "" || src == "default" {
			continue
		}
		if strings.HasPrefix(src, "preset:") {
			pName := normalizeStrategyPreset(strings.TrimPrefix(src, "preset:"))
			if seenPreset != "" && seenPreset != pName {
				return StrategyPresetCustom
			}
			seenPreset = pName
			continue
		}
		return StrategyPresetCustom
	}
	if seenPreset != "" {
		return seenPreset
	}
	return cfgPreset
}

// snapshotRuntimePolicyTransparency captures runtime policy, proxy_mode, override sources,
// revision, and instance_id under one consistent proxyPolicyMu read lock so /healthz and
// management endpoints can never emit a torn policy/revision pair (R6-P1-01).
func snapshotRuntimePolicyTransparency(effProfile Profile) runtimePolicySnapshotView {
	polSnap, overrideSources := snapshotProxyPolicyWithOverrides()
	cfgPreset := resolveConfiguredPreset(effProfile.StrategyPreset)
	activePreset := resolveActiveRuntimePreset(polSnap, effProfile)
	effPolicy := proxySpeedSummaryFromSnapshot(polSnap)
	return runtimePolicySnapshotView{
		Policy:           polSnap,
		InstanceID:       serverInstanceID,
		ConfiguredPreset: cfgPreset,
		EffectivePreset:  computeEffectivePreset(activePreset, overrideSources),
		EffectivePolicy:  effPolicy,
		OverrideSources:  overrideSources,
		Revision:         polSnap.Revision,
	}
}

func proxyPolicyTransparency(effProfile Profile) (configuredPreset string, effectivePolicy map[string]any, overrideSources map[string]string, revision uint64) {
	view := snapshotRuntimePolicyTransparency(effProfile)
	return view.ConfiguredPreset, view.EffectivePolicy, view.OverrideSources, view.Revision
}
