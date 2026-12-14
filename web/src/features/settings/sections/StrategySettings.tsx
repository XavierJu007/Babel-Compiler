import type { ProxySpeedSummary, StrategyPresetId } from '../../../api/types';
import StatusTag from '../../../components/ui/StatusTag';
import EffectivePolicySummary from '../../../shared/components/EffectivePolicySummary';
import { STRATEGY_PRESET_CARDS } from '../useSettingsDraft';

export interface StrategySettingsProps {
  strategyPreset: StrategyPresetId;
  isSubmitting: boolean;
  configuredPreset?: string;
  effectivePolicy?: ProxySpeedSummary | null;
  overrideSources?: Record<string, string> | null;
  policyRevision?: number;
  onSelectStrategyPreset: (presetId: StrategyPresetId) => void;
}

export default function StrategySettings({
  strategyPreset,
  isSubmitting,
  configuredPreset,
  effectivePolicy,
  overrideSources,
  policyRevision,
  onSelectStrategyPreset,
}: StrategySettingsProps) {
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
          tone={strategyPreset === 'local_only' ? 'local' : 'ok'}
          label={STRATEGY_PRESET_CARDS.find((c) => c.id === strategyPreset)?.label || strategyPreset}
        />
      </div>

      <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-4" role="radiogroup" aria-label="压缩策略预设">
        {STRATEGY_PRESET_CARDS.map((card) => {
          const selected = strategyPreset === card.id;
          return (
            <button
              key={card.id}
              type="button"
              role="radio"
              aria-checked={selected}
              disabled={isSubmitting}
              onClick={() => onSelectStrategyPreset(card.id)}
              className={[
                'flex flex-col items-start justify-between gap-2 rounded-[6px] border p-3.5 text-left transition-colors',
                selected
                  ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)]'
                  : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] hover:border-[var(--border-strong)]',
              ].join(' ')}
            >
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
            </button>
          );
        })}
      </div>

      {/* R2-P2-08: Transparent Effective Policy & Override Sources */}
      <EffectivePolicySummary
        configuredPreset={configuredPreset}
        effectivePolicy={effectivePolicy}
        overrideSources={overrideSources}
        policyRevision={policyRevision}
      />
    </section>
  );
}
