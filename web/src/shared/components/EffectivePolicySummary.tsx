import type { ProxySpeedSummary } from '../../api/types';
import StatusTag from '../../components/ui/StatusTag';
import { formatProxyModeMeta } from '../formatting/tokens';

export interface EffectivePolicySummaryProps {
  configuredPreset?: string;
  effectivePreset?: string;
  effectivePolicy?: ProxySpeedSummary | null;
  overrideSources?: Record<string, string> | null;
  policyRevision?: number;
  className?: string;
}

const PRESET_LABEL: Record<string, string> = {
  local_only: '仅本地压缩',
  instant: '极速模式',
  balanced: '平衡模式',
  custom: '自定义模式',
  compat_default: '兼容默认配置',
};

export default function EffectivePolicySummary({
  configuredPreset,
  effectivePreset,
  effectivePolicy,
  overrideSources,
  policyRevision,
  className = '',
}: EffectivePolicySummaryProps) {
  const overrideEntries = overrideSources
    ? Object.entries(overrideSources).filter(([, source]) => {
        const trimmed = String(source || '').trim();
        return trimmed !== '' && trimmed !== 'default' && !trimmed.startsWith('preset:');
      })
    : [];
  if (!configuredPreset && !effectivePolicy && overrideEntries.length === 0 && typeof policyRevision !== 'number') {
    return null;
  }

  const modeMeta = effectivePolicy?.proxy_mode ? formatProxyModeMeta(effectivePolicy.proxy_mode) : null;

  return (
    <div
      data-testid="effective-policy-summary"
      className={`space-y-2 border-t border-[var(--border-hairline)] pt-3 text-xs ${className}`.trim()}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-semibold text-[var(--text-primary)]">实际生效策略快照</span>
          {configuredPreset && (
            <StatusTag
              tone={configuredPreset === 'local_only' ? 'local' : configuredPreset === 'compat_default' ? 'warn' : 'info'}
              label={`配置预设：${PRESET_LABEL[configuredPreset] || configuredPreset}`}
            />
          )}
          {effectivePreset && effectivePreset !== configuredPreset && (
            <StatusTag
              tone={effectivePreset === 'custom' ? 'warn' : 'info'}
              label={`实际等效：${PRESET_LABEL[effectivePreset] || effectivePreset}`}
            />
          )}
          {modeMeta && <StatusTag tone={modeMeta.tone} label={`模式：${modeMeta.label}`} />}
          {overrideEntries.length > 0 && (
            <StatusTag tone="warn" label={`存在 ${overrideEntries.length} 项覆盖`} />
          )}
        </div>
        {typeof policyRevision === 'number' && (
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            策略版本 rev #{policyRevision}
          </span>
        )}
      </div>

      {effectivePolicy && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-xs text-[var(--text-secondary)] tabular-nums">
          <span>本地极速：{effectivePolicy.local_fast_path ? '开' : '关'}</span>
          <span>异步预热：{effectivePolicy.async_warmup ? '开' : '关'}</span>
          <span>编译预算：{effectivePolicy.compile_budget || '—'}</span>
          <span>工具蒸馏：{effectivePolicy.tool_result_distill || 'off'}</span>
          <span>代码去重：{effectivePolicy.enable_code_block_dedup === false ? '关' : '开'}</span>
          {typeof effectivePolicy.slim_tool_descriptions === 'boolean' && (
            <span>MCP 描述精简：{effectivePolicy.slim_tool_descriptions ? '开' : '关'}</span>
          )}
          {typeof effectivePolicy.adaptive_budget_tokens === 'number' && (
            <span>
              自适应预算：
              {effectivePolicy.adaptive_budget_tokens > 0
                ? `${effectivePolicy.adaptive_budget_tokens.toLocaleString()} tok`
                : '关闭'}
            </span>
          )}
          <span>最小字数：{effectivePolicy.min_runes}</span>
          <span className={effectivePolicy.bypass_prefix_cache_guard ? 'text-[var(--status-warn)]' : undefined}>
            缓存前缀保护：
            {effectivePolicy.bypass_prefix_cache_guard
              ? '已绕过（无缓存中转）'
              : effectivePolicy.skip_cache_control
                ? '开'
                : '关'}
          </span>
        </div>
      )}

      {overrideEntries.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5 border-t border-[var(--border-subtle)] pt-2">
          <span className="text-[var(--text-muted)]">参数覆盖来源：</span>
          {overrideEntries.map(([field, source]) => (
            <span
              key={field}
              className="rounded-[3px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-secondary)]"
            >
              {field} ← {source}
            </span>
          ))}
        </div>
      )}
    </div>
  );
}
