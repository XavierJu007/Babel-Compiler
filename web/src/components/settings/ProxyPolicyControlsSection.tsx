import { AlertTriangle, Check, RotateCcw, SlidersHorizontal } from 'lucide-react';
import type { ProxySpeedSummary, SafeProfile } from '../../api/types';
import type { DraftStrategyPreset } from '../../features/settings/useSettingsDraft';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';

export interface ProxyPolicyControlDraft {
  slimToolDescriptions: boolean;
  adaptiveBudgetInput: string;
  bypassPrefixCacheGuard: boolean;
}

export interface AdaptiveBudgetValidation {
  valid: boolean;
  value: number;
  error: string;
}

export const ADAPTIVE_BUDGET_MIN = 8000;
export const ADAPTIVE_BUDGET_MAX = 1_000_000;
export const ADAPTIVE_BUDGET_DEFAULT = 48000;

export const ADAPTIVE_BUDGET_PRESETS: Array<{ value: number; label: string }> = [
  { value: 0, label: '关闭 (0)' },
  { value: 32000, label: '32K' },
  { value: 48000, label: '48K 推荐' },
  { value: 64000, label: '64K' },
  { value: 128000, label: '128K' },
];

export function validateAdaptiveBudgetTokens(raw: string): AdaptiveBudgetValidation {
  const trimmed = String(raw ?? '').trim();
  if (!trimmed || !/^\d+$/.test(trimmed)) {
    return {
      valid: false,
      value: NaN,
      error: '阈值须为 0（关闭）或 8,000 – 1,000,000 之间的整数。',
    };
  }
  const num = Number(trimmed);
  if (!Number.isSafeInteger(num)) {
    return {
      valid: false,
      value: NaN,
      error: '阈值须为 0（关闭）或 8,000 – 1,000,000 之间的整数。',
    };
  }
  if (num === 0 || (num >= ADAPTIVE_BUDGET_MIN && num <= ADAPTIVE_BUDGET_MAX)) {
    return { valid: true, value: num, error: '' };
  }
  return {
    valid: false,
    value: NaN,
    error: `自适应预算须为 0（关闭）或介于 ${ADAPTIVE_BUDGET_MIN.toLocaleString()} 与 ${ADAPTIVE_BUDGET_MAX.toLocaleString()} 之间。`,
  };
}

export function defaultPolicyControlsForPreset(preset: DraftStrategyPreset): ProxyPolicyControlDraft {
  if (preset === 'local_only') {
    return {
      slimToolDescriptions: false,
      adaptiveBudgetInput: '0',
      bypassPrefixCacheGuard: false,
    };
  }
  return {
    slimToolDescriptions: true,
    adaptiveBudgetInput: String(ADAPTIVE_BUDGET_DEFAULT),
    bypassPrefixCacheGuard: false,
  };
}

export function resolvePolicyControlsFromServer(
  preset: DraftStrategyPreset,
  effectivePolicy?: ProxySpeedSummary | null,
  profile?: SafeProfile | null,
): ProxyPolicyControlDraft {
  const fallback = defaultPolicyControlsForPreset(preset);
  const slim =
    typeof effectivePolicy?.slim_tool_descriptions === 'boolean'
      ? effectivePolicy.slim_tool_descriptions
      : typeof profile?.slim_tool_descriptions === 'boolean'
        ? profile.slim_tool_descriptions
        : fallback.slimToolDescriptions;
  const budget =
    typeof effectivePolicy?.adaptive_budget_tokens === 'number' &&
    Number.isFinite(effectivePolicy.adaptive_budget_tokens)
      ? Math.max(0, Math.round(effectivePolicy.adaptive_budget_tokens))
      : typeof profile?.adaptive_budget_tokens === 'number' && Number.isFinite(profile.adaptive_budget_tokens)
        ? Math.max(0, Math.round(profile.adaptive_budget_tokens))
        : Number(fallback.adaptiveBudgetInput);
  const bypass =
    typeof effectivePolicy?.bypass_prefix_cache_guard === 'boolean'
      ? effectivePolicy.bypass_prefix_cache_guard
      : typeof profile?.bypass_prefix_cache_guard === 'boolean'
        ? profile.bypass_prefix_cache_guard
        : false;

  return {
    slimToolDescriptions: slim,
    adaptiveBudgetInput: String(budget),
    bypassPrefixCacheGuard: bypass,
  };
}

function formatExternalOverride(source?: string): string {
  const trimmed = String(source || '').trim();
  if (!trimmed || trimmed === 'default' || trimmed.startsWith('preset:') || trimmed === 'runtime_api') {
    return '';
  }
  if (trimmed.startsWith('env:') || trimmed === 'cli_flag' || trimmed.startsWith('cli:')) {
    return trimmed;
  }
  return '';
}

export interface ProxyPolicyControlsSectionProps {
  controls: ProxyPolicyControlDraft;
  controlsDirty: boolean;
  strategyPreset: DraftStrategyPreset;
  overrideSources?: Record<string, string> | null;
  isOffline: boolean;
  isSubmitting: boolean;
  applyingPolicy: boolean;
  policyStatus?: { tone: 'ok' | 'warn' | 'error'; text: string } | null;
  onChange: (patch: Partial<ProxyPolicyControlDraft>) => void;
  onApplyPolicy: () => void;
  onResetPolicy: () => void;
}

export default function ProxyPolicyControlsSection({
  controls,
  controlsDirty,
  strategyPreset,
  overrideSources,
  isOffline,
  isSubmitting,
  applyingPolicy,
  policyStatus,
  onChange,
  onApplyPolicy,
  onResetPolicy,
}: ProxyPolicyControlsSectionProps) {
  const disabled = isSubmitting || applyingPolicy;
  const budgetCheck = validateAdaptiveBudgetTokens(controls.adaptiveBudgetInput);

  const slimOverride = formatExternalOverride(overrideSources?.slim_tool_descriptions);
  const budgetOverride = formatExternalOverride(overrideSources?.adaptive_budget_tokens);
  const bypassOverride = formatExternalOverride(overrideSources?.bypass_prefix_cache_guard);

  return (
    <div
      data-testid="proxy-policy-controls"
      className="space-y-3 border-t border-[var(--border-hairline)] pt-3.5"
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          <SlidersHorizontal className="h-3.5 w-3.5 text-[var(--accent-cyan)]" aria-hidden="true" />
          <h3 className="m-0 text-balance text-xs font-semibold text-[var(--text-primary)]">
            运行时精细策略开关（MCP 描述精简 · 自适应预算 · 无缓存中转）
          </h3>
          {controlsDirty && <StatusTag tone="warn" label="待应用" />}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {controlsDirty && (
            <Button size="sm" variant="ghost" disabled={disabled} onClick={onResetPolicy}>
              <RotateCcw className="h-3 w-3" aria-hidden="true" />
              <span>还原</span>
            </Button>
          )}
          <Button
            size="sm"
            variant={controlsDirty ? 'primary' : 'secondary'}
            loading={applyingPolicy}
            disabled={isOffline || disabled || !controlsDirty || !budgetCheck.valid}
            onClick={onApplyPolicy}
          >
            <Check className="h-3.5 w-3.5" aria-hidden="true" />
            <span>{applyingPolicy ? '应用中…' : '立即应用策略'}</span>
          </Button>
        </div>
      </div>

      {policyStatus && (
        <div
          role={policyStatus.tone === 'error' ? 'alert' : 'status'}
          aria-live="polite"
          className={[
            'border-t border-b px-3 py-2 text-xs',
            policyStatus.tone === 'error'
              ? 'border-[var(--status-error)]/40 bg-[var(--status-error-tint)] text-[var(--status-error)]'
              : policyStatus.tone === 'warn'
                ? 'border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] text-[var(--status-warn)]'
                : 'border-[var(--status-ok)]/40 bg-[var(--status-ok-tint)] text-[var(--status-ok)]',
          ].join(' ')}
        >
          {policyStatus.text}
        </div>
      )}

      <div className="divide-y divide-[var(--border-subtle)] border-t border-[var(--border-subtle)]">
        {/* 1. Deterministic MCP Tool Description Slimming */}
        <div className="flex flex-col gap-2 py-3 sm:flex-row sm:items-start sm:justify-between sm:gap-4">
          <div className="min-w-0 space-y-1">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs font-semibold text-[var(--text-primary)]">
                确定性 MCP 工具描述精简
              </span>
              <code className="font-mono text-xs text-[var(--text-muted)]">slim_tool_descriptions</code>
              <StatusTag tone="local" label="<1ms 无损结构" />
              {slimOverride && <StatusTag tone="warn" label={`覆盖：${slimOverride}`} />}
            </div>
            <p className="m-0 text-xs leading-relaxed text-[var(--text-muted)]">
              自动移除 MCP/OpenAPI 工具描述中与 JSON Schema 重复的参数表与客套句，严格保留参数名、类型、枚举、正则与禁止约束（平衡/极速模式默认开启，仅本地压缩默认关闭）。
            </p>
          </div>
          <label className="inline-flex shrink-0 items-center gap-2 pt-0.5 text-xs font-medium text-[var(--text-primary)]">
            <input
              type="checkbox"
              aria-label="确定性 MCP 工具描述精简"
              disabled={disabled}
              checked={controls.slimToolDescriptions}
              onChange={(e) => onChange({ slimToolDescriptions: e.target.checked })}
              className="h-4 w-4 accent-[var(--accent-primary)]"
            />
            <span className="min-w-[3.25rem] font-mono text-xs text-[var(--text-secondary)]">
              {controls.slimToolDescriptions ? '已开启' : '已关闭'}
            </span>
          </label>
        </div>

        {/* 2. Adaptive Context Budget */}
        <div className="space-y-2 py-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2">
              <label
                htmlFor="settings-adaptive-budget-input"
                className="text-xs font-semibold text-[var(--text-primary)]"
              >
                自适应上下文预算阈值
              </label>
              <code className="font-mono text-xs text-[var(--text-muted)]">adaptive_budget_tokens</code>
              <StatusTag
                tone={!budgetCheck.valid ? 'error' : budgetCheck.value > 0 ? 'info' : 'neutral'}
                label={
                  !budgetCheck.valid
                    ? '范围无效'
                    : budgetCheck.value > 0
                      ? `${budgetCheck.value.toLocaleString()} tok`
                      : '已关闭'
                }
              />
              {budgetOverride && <StatusTag tone="warn" label={`覆盖：${budgetOverride}`} />}
            </div>
          </div>

          <p className="m-0 text-xs leading-relaxed text-[var(--text-muted)]">
            当单次请求估算输入达到阈值时，自动增强早期历史工具输出蒸馏以防长会话上下文超限；设为 0 关闭，有效范围 8,000–1,000,000（平衡/极速模式默认 48,000，仅本地压缩默认关闭）。
          </p>

          <div className="flex flex-wrap items-center gap-2 pt-0.5">
            <div className="inline-flex items-center gap-1.5">
              <input
                id="settings-adaptive-budget-input"
                type="number"
                inputMode="numeric"
                aria-label="自适应上下文预算阈值"
                aria-invalid={!budgetCheck.valid}
                min={0}
                max={ADAPTIVE_BUDGET_MAX}
                step={1000}
                disabled={disabled}
                value={controls.adaptiveBudgetInput}
                onChange={(e) => onChange({ adaptiveBudgetInput: e.target.value })}
                placeholder="48000"
                className={[
                  'h-8 w-36 rounded-[4px] border bg-[var(--bg-inset)] px-2.5 font-mono text-xs tabular-nums text-[var(--text-primary)]',
                  budgetCheck.valid ? 'border-[var(--border-hairline)]' : 'border-[var(--status-error)]',
                ].join(' ')}
              />
              <span className="font-mono text-xs text-[var(--text-muted)]">tokens</span>
            </div>

            <div
              role="group"
              aria-label="自适应上下文预算快捷档位"
              className="flex flex-wrap items-center gap-1"
            >
              {ADAPTIVE_BUDGET_PRESETS.map((preset) => {
                const active = budgetCheck.valid && budgetCheck.value === preset.value;
                return (
                  <button
                    key={preset.value}
                    type="button"
                    disabled={disabled}
                    aria-pressed={active}
                    onClick={() => onChange({ adaptiveBudgetInput: String(preset.value) })}
                    className={[
                      'h-7 rounded-[4px] border px-2 font-mono text-xs transition-colors',
                      active
                        ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                        : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]',
                    ].join(' ')}
                  >
                    {preset.label}
                  </button>
                );
              })}
            </div>
          </div>

          {!budgetCheck.valid && (
            <div role="alert" data-testid="adaptive-budget-error" className="text-xs text-[var(--status-error)]">
              {budgetCheck.error}
            </div>
          )}
        </div>

        {/* 3. Opt-in No-Cache Relay Switch (bypass_prefix_cache_guard) */}
        <div className="space-y-2 py-3">
          <div className="flex flex-col gap-2 sm:flex-row sm:items-start sm:justify-between sm:gap-4">
            <div className="min-w-0 space-y-1">
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-xs font-semibold text-[var(--text-primary)]">
                  无缓存中转站模式（绕过 Prompt Cache 前缀保护）
                </span>
                <code className="font-mono text-xs text-[var(--text-muted)]">bypass_prefix_cache_guard</code>
                <StatusTag
                  tone={controls.bypassPrefixCacheGuard ? 'warn' : 'ok'}
                  label={controls.bypassPrefixCacheGuard ? '已绕过保护' : '默认受保护'}
                />
                {bypassOverride && <StatusTag tone="warn" label={`覆盖：${bypassOverride}`} />}
              </div>
              <p className="m-0 text-xs leading-relaxed text-[var(--text-muted)]">
                所有预设默认关闭以 100% 保护官方 Anthropic / OpenAI Prompt Cache 命中率。仅当你接入的中转站不提供或不计费提示词缓存时手动开启，以允许压缩带 cache_control 标记的历史轮次。
              </p>
            </div>
            <label className="inline-flex shrink-0 items-center gap-2 pt-0.5 text-xs font-medium text-[var(--text-primary)]">
              <input
                type="checkbox"
                aria-label="无缓存中转站模式"
                disabled={disabled}
                checked={controls.bypassPrefixCacheGuard}
                onChange={(e) => onChange({ bypassPrefixCacheGuard: e.target.checked })}
                className="h-4 w-4 accent-[var(--status-warn)]"
              />
              <span
                className={`min-w-[3.25rem] font-mono text-xs ${
                  controls.bypassPrefixCacheGuard ? 'text-[var(--status-warn)]' : 'text-[var(--text-secondary)]'
                }`}
              >
                {controls.bypassPrefixCacheGuard ? '已开启' : '已关闭'}
              </span>
            </label>
          </div>

          {controls.bypassPrefixCacheGuard && (
            <div
              role="status"
              data-testid="bypass-cache-guard-warning"
              className="flex items-start gap-2 border-t border-b border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] px-3 py-2 text-xs leading-relaxed text-[var(--status-warn)]"
            >
              <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              <span>
                已启用无缓存中转站兼容模式：历史带 cache_control 的前缀块将参与压缩并在响应中附带{' '}
                <code className="font-mono">X-Babel-Cache-Guard: bypassed</code> 审计头。若改回官方上游或支持缓存计费的中转站，请及时关闭以避免缓存失效。
                {strategyPreset === 'local_only'
                  ? '（当前为仅本地压缩预设，后端仍保持零远程改写安全边界。）'
                  : ''}
              </span>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
