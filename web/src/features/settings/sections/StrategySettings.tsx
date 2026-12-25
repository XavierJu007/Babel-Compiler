import type { ProxySpeedSummary, StrategyPresetId } from '../../../api/types';
import MCPToolFilterSection from '../../../components/settings/MCPToolFilterSection';
import ProxyPolicyControlsSection, {
  type ProxyPolicyControlDraft,
} from '../../../components/settings/ProxyPolicyControlsSection';
import StatusTag from '../../../components/ui/StatusTag';
import EffectivePolicySummary from '../../../shared/components/EffectivePolicySummary';
import {
  STRATEGY_PRESET_CARDS,
  type DraftStrategyPreset,
  type MCPToolPolicyDraft,
} from '../useSettingsDraft';

export interface StrategySettingsProps {
  strategyPreset: DraftStrategyPreset;
  isOffline: boolean;
  isSubmitting: boolean;
  configuredPreset?: string;
  effectivePreset?: string;
  effectivePolicy?: ProxySpeedSummary | null;
  overrideSources?: Record<string, string> | null;
  policyRevision?: number;
  policyControls: ProxyPolicyControlDraft;
  policyControlsDirty: boolean;
  applyingPolicy: boolean;
  policyStatus?: { tone: 'ok' | 'warn' | 'error'; text: string } | null;
  mcpToolPolicy: MCPToolPolicyDraft;
  mcpPolicyDirty: boolean;
  canQuickApplyMcpPolicy: boolean;
  applyingMcpPolicy: boolean;
  mcpPolicyStatus?: { tone: 'ok' | 'warn' | 'error'; text: string } | null;
  onSelectStrategyPreset: (presetId: StrategyPresetId) => void;
  onChangePolicyControls: (patch: Partial<ProxyPolicyControlDraft>) => void;
  onApplyPolicyControls: () => void;
  onResetPolicyControls: () => void;
  onChangeMcpToolPolicy: (next: MCPToolPolicyDraft) => void;
  onApplyMcpToolPolicy: () => void;
  onResetMcpToolPolicy: () => void;
}

export default function StrategySettings({
  strategyPreset,
  isOffline,
  isSubmitting,
  configuredPreset,
  effectivePreset,
  effectivePolicy,
  overrideSources,
  policyRevision,
  policyControls,
  policyControlsDirty,
  applyingPolicy,
  policyStatus,
  mcpToolPolicy,
  mcpPolicyDirty,
  canQuickApplyMcpPolicy,
  applyingMcpPolicy,
  mcpPolicyStatus,
  onSelectStrategyPreset,
  onChangePolicyControls,
  onApplyPolicyControls,
  onResetPolicyControls,
  onChangeMcpToolPolicy,
  onApplyMcpToolPolicy,
  onResetMcpToolPolicy,
}: StrategySettingsProps) {
  const isCompatDefault = strategyPreset === 'compat_default';
  const badgeLabel = isCompatDefault
    ? '兼容默认配置'
    : STRATEGY_PRESET_CARDS.find((c) => c.id === strategyPreset)?.label || strategyPreset;

  return (
    <section className="babel-hairline-panel space-y-3 p-4" aria-label="压缩策略">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
        <div>
          <div className="flex items-center gap-2">
            <span className="font-mono text-xs font-medium text-[var(--accent-cyan)]">03 · STRATEGY</span>
            <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">压缩策略</h2>
          </div>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            选择开箱即用的运行策略预设，免去手动组合十余项底层开关。
          </p>
        </div>
        <StatusTag
          tone={strategyPreset === 'local_only' ? 'local' : isCompatDefault ? 'warn' : 'ok'}
          label={badgeLabel}
        />
      </div>

      {isCompatDefault && (
        <div
          data-testid="strategy-compat-default-hint"
          className="border-b border-[var(--border-hairline)] pb-3 text-xs leading-relaxed text-[var(--status-warn)]"
        >
          当前方案使用 CLI 兼容默认配置（compat_default），未显式绑定预设；修改其他字段并保存将保留该兼容策略，如需切换请直接点选下方任一预设卡片。
        </div>
      )}

      <fieldset className="m-0 border-0 p-0">
        <legend className="sr-only">压缩策略预设</legend>
        <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-4">
          {STRATEGY_PRESET_CARDS.map((card) => {
            const selected = strategyPreset === card.id;
            return (
              <label
                key={card.id}
                className={[
                  'flex flex-col items-start justify-between gap-2 rounded-[6px] border p-3.5 text-left transition-colors focus-within:ring-2 focus-within:ring-[var(--accent-primary)] focus-within:ring-offset-1 focus-within:ring-offset-[var(--bg-canvas)]',
                  isSubmitting ? 'cursor-not-allowed opacity-70' : 'cursor-pointer',
                  selected
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)]'
                    : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] hover:border-[var(--border-strong)]',
                ].join(' ')}
              >
                <input
                  type="radio"
                  name="strategy_preset"
                  value={card.id}
                  checked={selected}
                  disabled={isSubmitting}
                  onChange={() => onSelectStrategyPreset(card.id)}
                  className="sr-only"
                />
                <div className="w-full space-y-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-sm font-semibold text-[var(--text-primary)]">{card.label}</span>
                    {card.badge && <StatusTag tone="ok" label={card.badge} />}
                  </div>
                  <p className="m-0 text-xs leading-relaxed text-[var(--text-secondary)]">{card.summary}</p>
                </div>
                <ul className="m-0 list-disc space-y-0.5 pl-4 text-xs text-[var(--text-muted)]">
                  {card.bullets.map((b) => (
                    <li key={b}>{b}</li>
                  ))}
                </ul>
              </label>
            );
          })}
        </div>
      </fieldset>

      {/* Milestone 1 (v2.7.0): Fine-grained runtime policy controls */}
      <ProxyPolicyControlsSection
        controls={policyControls}
        controlsDirty={policyControlsDirty}
        strategyPreset={strategyPreset}
        overrideSources={overrideSources}
        isOffline={isOffline}
        isSubmitting={isSubmitting}
        applyingPolicy={applyingPolicy}
        policyStatus={policyStatus}
        onChange={onChangePolicyControls}
        onApplyPolicy={onApplyPolicyControls}
        onResetPolicy={onResetPolicyControls}
      />

      {/* Milestone A (v3.1.0): MCP active pruning & dynamic injection policy */}
      <MCPToolFilterSection
        policy={mcpToolPolicy}
        policyDirty={mcpPolicyDirty}
        strategyPreset={strategyPreset}
        isOffline={isOffline}
        isSubmitting={isSubmitting}
        canQuickApply={canQuickApplyMcpPolicy}
        applyingPolicy={applyingMcpPolicy}
        policyStatus={mcpPolicyStatus}
        onChange={onChangeMcpToolPolicy}
        onApplyPolicy={onApplyMcpToolPolicy}
        onResetPolicy={onResetMcpToolPolicy}
      />

      {/* R2-P2-08: Transparent Effective Policy & Override Sources */}
      <EffectivePolicySummary
        configuredPreset={configuredPreset}
        effectivePreset={effectivePreset}
        effectivePolicy={effectivePolicy}
        overrideSources={overrideSources}
        policyRevision={policyRevision}
      />
    </section>
  );
}
