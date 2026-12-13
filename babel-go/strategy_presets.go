package main

import (
	"fmt"
	"os"
	"strings"
)

const (
	StrategyPresetLocalOnly = "local_only"
	StrategyPresetBalanced  = "balanced"
	StrategyPresetCustom    = "custom"
)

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
	case "", "local_only", "local", "balanced", "custom":
		return nil
	default:
		return fmt.Errorf("无效的策略预设: %q（仅支持 local_only / balanced / custom）", raw)
	}
}

func supportedStrategyPresets() []StrategyPresetSpec {
	return []StrategyPresetSpec{
		{
			ID:          StrategyPresetLocalOnly,
			Label:       "仅本地压缩",
			Description: "不调用额外编译模型，仅使用 <1ms 本地确定性压缩与工具结果瘦身，零额外模型开销。",
			Policy: map[string]any{
				"local_fast_path":            true,
				"async_warmup":               false,
				"skip_cache_control":         true,
				"compress_tool_results":      true,
				"compress_tool_descriptions": false,
				"tool_result_distill":        "off",
			},
		},
		{
			ID:          StrategyPresetBalanced,
			Label:       "平衡模式",
			Description: "本地快路径 + 异步预热 + 缓存复用 + 上游缓存前缀保护，适合日常 Coding Agent 流量。",
			Recommended: true,
			Policy: map[string]any{
				"local_fast_path":            true,
				"async_warmup":               true,
				"skip_cache_control":         true,
				"compress_tool_results":      true,
				"auto_repair_literals":       true,
				"compress_tool_descriptions": false,
				"tool_result_distill":        "epoch",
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
	strPtr := func(v string) *string { return &v }
	switch norm {
	case StrategyPresetLocalOnly:
		return proxyPolicyPatch{
			LocalFastPath:            boolPtr(true),
			AsyncWarmup:              boolPtr(false),
			SkipCacheControl:         boolPtr(true),
			CompressToolResults:      boolPtr(true),
			CompressToolDescriptions: boolPtr(false),
			ToolResultDistill:        strPtr("off"),
		}, true, nil
	case StrategyPresetBalanced:
		return proxyPolicyPatch{
			LocalFastPath:            boolPtr(true),
			AsyncWarmup:              boolPtr(true),
			SkipCacheControl:         boolPtr(true),
			CompressToolResults:      boolPtr(true),
			AutoRepairLiterals:       boolPtr(true),
			CompressToolDescriptions: boolPtr(false),
			ToolResultDistill:        strPtr("epoch"),
			CompileBudget:            strPtr("5s"),
		}, true, nil
	default:
		return proxyPolicyPatch{}, false, nil
	}
}

func applyStrategyPresetToRuntime(preset string) error {
	norm := normalizeStrategyPreset(preset)
	patch, ok, err := buildStrategyPresetPatch(norm)
	if err != nil {
		return err
	}
	dryRunLab.SyncPreset(norm)
	if !ok {
		return nil
	}
	return updateProxyPolicyWithSource(patch, "preset:"+norm)
}

// applyStrategyPresetOnStartup applies a saved profile strategy preset while honoring
// explicit BABEL_PROXY_* environment variable overrides.
func applyStrategyPresetOnStartup(preset string) error {
	norm := normalizeStrategyPreset(preset)
	patch, ok, err := buildStrategyPresetPatch(norm)
	if err != nil {
		return err
	}
	dryRunLab.SyncPreset(norm)
	if !ok {
		return nil
	}
	if _, set := os.LookupEnv("BABEL_PROXY_LOCAL_FAST"); set {
		patch.LocalFastPath = nil
	}
	if _, set := os.LookupEnv("BABEL_PROXY_ASYNC_WARMUP"); set {
		patch.AsyncWarmup = nil
	}
	if _, set := os.LookupEnv("BABEL_PROXY_SKIP_CACHE_CONTROL"); set {
		patch.SkipCacheControl = nil
	}
	if _, set := os.LookupEnv("BABEL_PROXY_COMPRESS_TOOL_RESULTS"); set {
		patch.CompressToolResults = nil
	}
	if _, set := os.LookupEnv("BABEL_PROXY_AUTO_REPAIR_LITERALS"); set {
		patch.AutoRepairLiterals = nil
	}
	if _, set := os.LookupEnv("BABEL_PROXY_COMPRESS_TOOL_DESCRIPTIONS"); set {
		patch.CompressToolDescriptions = nil
	}
	if _, set := os.LookupEnv("BABEL_PROXY_TOOL_RESULT_DISTILL"); set {
		patch.ToolResultDistill = nil
	}
	if _, set := os.LookupEnv("BABEL_PROXY_COMPILE_BUDGET"); set {
		patch.CompileBudget = nil
	}
	return updateProxyPolicyWithSource(patch, "preset:"+norm)
}

func proxyPolicyTransparency(effProfile Profile) (configuredPreset string, effectivePolicy map[string]any, overrideSources map[string]string, revision uint64) {
	configuredPreset = normalizeStrategyPreset(effProfile.StrategyPreset)
	effectivePolicy = proxySpeedSummary()
	overrideSources, revision = proxyPolicyOverrideSourcesSnapshot()
	return configuredPreset, effectivePolicy, overrideSources, revision
}
