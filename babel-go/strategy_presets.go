package main

import (
	"fmt"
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

func applyStrategyPresetToRuntime(preset string) error {
	norm := normalizeStrategyPreset(preset)
	if err := validateStrategyPreset(norm); err != nil {
		return err
	}
	boolPtr := func(v bool) *bool { return &v }
	strPtr := func(v string) *string { return &v }
	switch norm {
	case StrategyPresetLocalOnly:
		return updateProxyPolicy(proxyPolicyPatch{
			LocalFastPath:            boolPtr(true),
			AsyncWarmup:              boolPtr(false),
			SkipCacheControl:         boolPtr(true),
			CompressToolResults:      boolPtr(true),
			CompressToolDescriptions: boolPtr(false),
			ToolResultDistill:        strPtr("off"),
		})
	case StrategyPresetBalanced:
		return updateProxyPolicy(proxyPolicyPatch{
			LocalFastPath:            boolPtr(true),
			AsyncWarmup:              boolPtr(true),
			SkipCacheControl:         boolPtr(true),
			CompressToolResults:      boolPtr(true),
			AutoRepairLiterals:       boolPtr(true),
			CompressToolDescriptions: boolPtr(false),
			ToolResultDistill:        strPtr("epoch"),
			CompileBudget:            strPtr("5s"),
		})
	default:
		return nil
	}
}
