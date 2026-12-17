import { useState } from 'react';
import { FlaskConical, Play, RotateCcw, Square, Table2, Zap } from 'lucide-react';
import { apiClient } from '../../../api/client';
import type {
  DryRunLabResponse,
  DryRunStrategyComparison,
  ExperimentState,
  ProxyMode,
} from '../../../api/types';
import Button from '../../../components/ui/Button';
import StatusTag, { type StatusTone } from '../../../components/ui/StatusTag';
import { useToast } from '../../../components/ui/ToastProvider';
import { useRuntime } from '../../../runtime/RuntimeContext';
import { useServerQuery } from '../../../runtime/useServerQuery';
import {
  formatDurationSeconds,
  formatExactTokens,
  formatExperimentStateMeta,
  formatProxyModeMeta,
  formatSignedUsd,
} from '../../../shared/formatting/tokens';

export interface DryRunLabPanelProps {
  authRevision: number;
  refreshSignal?: number;
  onPolicyChanged?: (action?: 'start' | 'reset' | 'stop' | 'enable_compression') => void;
}

const OVERHEAD_LABEL: Record<string, string> = {
  low: '低',
  medium: '中',
  high: '高',
};

const PRESET_LABEL: Record<string, string> = {
  local_only: '仅本地压缩',
  instant: '极速模式',
  balanced: '平衡模式',
  custom: '自定义模式',
  compat_default: '兼容默认配置',
};

function resolveComparabilityMeta(row: DryRunStrategyComparison): {
  kind: 'measured' | 'partial_measured' | 'projected';
  label: string;
  tone: StatusTone;
  sourceLabel: string;
} {
  const rawComp = row.comparability;
  const kind: 'measured' | 'partial_measured' | 'projected' =
    rawComp === 'measured' || rawComp === 'partial_measured' || rawComp === 'projected'
      ? rawComp
      : row.basis === 'measured_dry_run'
        ? 'measured'
        : row.basis === 'measured_local'
          ? 'partial_measured'
          : row.basis === 'projected_deep_estimate' || row.strategy === 'deep'
            ? 'projected'
            : row.strategy === 'local_only'
              ? 'partial_measured'
              : 'measured';

  const defaultSource =
    kind === 'measured'
      ? 'Dry-Run 实测'
      : kind === 'partial_measured'
        ? '观察到的本地缩减'
        : '启发式外推';

  const sourceLabel = row.source_label?.trim() || defaultSource;

  if (kind === 'measured') {
    return { kind, label: '实测', tone: 'ok', sourceLabel };
  }
  if (kind === 'partial_measured') {
    return { kind, label: '部分实测', tone: 'local', sourceLabel };
  }
  return { kind, label: '启发式外推 · 预测', tone: 'neutral', sourceLabel };
}

export default function DryRunLabPanel({
  authRevision,
  refreshSignal = 0,
  onPolicyChanged,
}: DryRunLabPanelProps) {
  const { pushToast } = useToast();
  const { isOffline, policy, strategyPreset, refreshHealth } = useRuntime();
  const [busyAction, setBusyAction] = useState<string | null>(null);
  const [showSamples, setShowSamples] = useState(false);

  const labQuery = useServerQuery<DryRunLabResponse>({
    queryFn: (signal) => apiClient.getDryRunLab(signal),
    deps: [authRevision, refreshSignal],
    pollIntervalMs: 10000,
    paused: isOffline,
    reportOfflineOnNetworkError: false,
  });

  const lab = labQuery.data;

  const proxyMode: ProxyMode =
    lab?.proxy_mode === 'active' || lab?.proxy_mode === 'dry_run' || lab?.proxy_mode === 'passthrough'
      ? lab.proxy_mode
      : lab?.active
        ? 'dry_run'
        : policy;

  const experimentState: ExperimentState =
    lab?.experiment_state === 'idle' || lab?.experiment_state === 'running' || lab?.experiment_state === 'completed'
      ? lab.experiment_state
      : lab?.active
        ? 'running'
        : (lab?.observed_requests ?? 0) > 0
          ? 'completed'
          : 'idle';

  const isRunning = experimentState === 'running' || Boolean(lab?.active);
  const proxyModeMeta = formatProxyModeMeta(proxyMode);
  const expStateMeta = formatExperimentStateMeta(experimentState);
  const activePreset = lab?.started_preset || lab?.active_preset || strategyPreset || 'balanced';

  const runLabAction = async (
    action: 'start' | 'reset' | 'stop' | 'enable_compression',
    successMsg: string,
    toastTone: 'ok' | 'info' | 'warn',
  ) => {
    setBusyAction(action);
    try {
      const res = await apiClient.mutateDryRunLab({ action });
      labQuery.setData(res.lab);
      pushToast({ title: successMsg, tone: toastTone });
      void refreshHealth();
      onPolicyChanged?.(action);
    } catch (err) {
      const msg = err instanceof Error ? err.message : '执行 Dry-Run 实验操作失败';
      pushToast({ title: 'Dry-Run 实验室操作失败', description: msg, tone: 'error' });
    } finally {
      setBusyAction(null);
    }
  };

  const strategies: DryRunStrategyComparison[] =
    lab?.strategy_comparison && lab.strategy_comparison.length > 0
      ? lab.strategy_comparison
      : [
          {
            strategy: 'local_only',
            label: '本地压缩',
            potential_saved_tokens: 0,
            potential_savings_rate_pct: 0,
            estimated_overhead: 'low',
            estimated_compiler_cost_usd: 0,
            basis: 'measured_local',
            comparability: 'partial_measured',
            source_label: '观察到的本地缩减',
          },
          {
            strategy: 'balanced',
            label:
              activePreset !== 'balanced'
                ? `当前策略（${PRESET_LABEL[activePreset] || activePreset}）`
                : '当前策略（平衡模式）',
            potential_saved_tokens: lab?.potential_saved_tokens ?? 0,
            potential_savings_rate_pct: lab?.potential_savings_rate_pct ?? 0,
            estimated_overhead: 'medium',
            estimated_compiler_cost_usd: lab?.estimated_compiler_cost_usd ?? 0,
            basis: 'measured_dry_run',
            comparability: 'measured',
            source_label: 'Dry-Run 实测',
            effective_preset: activePreset,
          },
          {
            strategy: 'deep',
            label: '深度压缩',
            potential_saved_tokens: 0,
            potential_savings_rate_pct: 0,
            estimated_overhead: 'high',
            estimated_compiler_cost_usd: 0,
            basis: 'projected_deep_estimate',
            comparability: 'projected',
            source_label: '启发式外推',
          },
        ];

  return (
    <section
      aria-label="Dry-Run 实验室"
      data-testid="dry-run-lab-panel"
      className="babel-hairline-panel overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex flex-wrap items-center gap-2">
          <FlaskConical className="h-4 w-4 text-[var(--status-warn)]" aria-hidden="true" />
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">Dry-Run 实验室</h2>
          <StatusTag
            data-testid="dry-run-proxy-mode"
            tone={proxyModeMeta.tone}
            label={`代理模式：${proxyModeMeta.label}`}
          />
          <StatusTag
            data-testid="dry-run-experiment-state"
            tone={expStateMeta.tone}
            label={`实验状态：${expStateMeta.label}`}
          />
          {lab?.started_preset && (
            <StatusTag
              tone="info"
              label={`实验策略：${PRESET_LABEL[lab.started_preset] || lab.started_preset}`}
            />
          )}
          {lab?.mixed_policy && <StatusTag tone="warn" label="混合策略实验" />}
          <span className="text-xs text-[var(--text-muted)]">
            实验估算结果 · 不计入已实现节省
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {isRunning ? (
            <>
              <Button
                size="sm"
                variant="secondary"
                disabled={isOffline || busyAction !== null}
                loading={busyAction === 'stop'}
                onClick={() =>
                  void runLabAction(
                    'stop',
                    '已结束 Dry-Run 实验，代理已切换为仅透传（不改写请求）',
                    'info',
                  )
                }
              >
                <Square className="h-3 w-3" aria-hidden="true" />
                <span>结束实验（保持透传）</span>
              </Button>
              <Button
                size="sm"
                variant="secondary"
                aria-pressed={showSamples}
                onClick={() => setShowSamples((v) => !v)}
              >
                <Table2 className="h-3.5 w-3.5" aria-hidden="true" />
                <span>查看样本 ({lab?.recent_samples?.length ?? 0})</span>
              </Button>
              <Button
                size="sm"
                variant="primary"
                disabled={isOffline || busyAction !== null}
                loading={busyAction === 'enable_compression'}
                onClick={() =>
                  void runLabAction(
                    'enable_compression',
                    '已结束 Dry-Run 实验并启用实时压缩',
                    'ok',
                  )
                }
              >
                <Zap className="h-3.5 w-3.5" aria-hidden="true" />
                <span>启用实时压缩</span>
              </Button>
            </>
          ) : (
            <>
              <Button
                size="sm"
                variant={proxyMode === 'passthrough' ? 'secondary' : 'primary'}
                disabled={isOffline || busyAction !== null}
                loading={busyAction === 'start'}
                onClick={() =>
                  void runLabAction(
                    'start',
                    '已开启 Dry-Run 观察实验（不改写上游请求，若已启用编译/校验模型仍会产生真实调用费用）',
                    'warn',
                  )
                }
              >
                <Play className="h-3 w-3" aria-hidden="true" />
                <span>开始 Dry-Run 实验</span>
              </Button>
              {proxyMode === 'passthrough' && (
                <Button
                  size="sm"
                  variant="primary"
                  disabled={isOffline || busyAction !== null}
                  loading={busyAction === 'enable_compression'}
                  onClick={() =>
                    void runLabAction('enable_compression', '已退出仅透传并启用实时压缩', 'ok')
                  }
                >
                  <Zap className="h-3.5 w-3.5" aria-hidden="true" />
                  <span>启用实时压缩</span>
                </Button>
              )}
              {((lab?.observed_requests ?? 0) > 0 || experimentState === 'completed') && (
                <>
                  <Button
                    size="sm"
                    variant="secondary"
                    aria-pressed={showSamples}
                    onClick={() => setShowSamples((v) => !v)}
                  >
                    <Table2 className="h-3.5 w-3.5" aria-hidden="true" />
                    <span>查看样本 ({lab?.recent_samples?.length ?? 0})</span>
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    disabled={isOffline || busyAction !== null}
                    loading={busyAction === 'reset'}
                    onClick={() =>
                      void runLabAction('reset', '已清空 Dry-Run 实验记录（保持当前运行模式）', 'info')
                    }
                  >
                    <RotateCcw className="h-3 w-3" aria-hidden="true" />
                    <span>重置</span>
                  </Button>
                </>
              )}
            </>
          )}
        </div>
      </div>

      <div className="space-y-4 p-4">
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-2 text-xs text-[var(--text-secondary)]">
          <span>
            费用与截止说明：观察模式不会改写发往上游的请求，但仍可能按策略调用已配置的编译/校验/后台预热模型并产生实际费用。
          </span>
          {lab?.completed_at && (
            <span className="font-mono text-[var(--text-muted)]">
              快照截止 {lab.completed_at}（结束后的迟到预热调用不计入该快照）
            </span>
          )}
        </div>

        {/* Core Experiment Stats */}
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-5">
          <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2">
            <div className="text-xs text-[var(--text-muted)]">运行时间</div>
            <div className="mt-1 font-mono text-lg font-semibold text-[var(--text-primary)] tabular-nums">
              {formatDurationSeconds(lab?.elapsed_sec)}
            </div>
          </div>
          <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2">
            <div className="text-xs text-[var(--text-muted)]">观察请求</div>
            <div className="mt-1 font-mono text-lg font-semibold text-[var(--text-primary)] tabular-nums">
              {(lab?.observed_requests ?? 0).toLocaleString()}
            </div>
          </div>
          <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2">
            <div className="text-xs text-[var(--text-muted)]">潜在可省 Token</div>
            <div className="mt-1 font-mono text-lg font-semibold text-[var(--status-warn)] tabular-nums">
              {formatExactTokens(lab?.potential_saved_tokens ?? 0)}
            </div>
          </div>
          <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2">
            <div className="text-xs text-[var(--text-muted)]">潜在节省率</div>
            <div className="mt-1 font-mono text-lg font-semibold text-[var(--status-warn)] tabular-nums">
              {(lab?.potential_savings_rate_pct ?? 0).toFixed(1)}%
            </div>
          </div>
          <div className="col-span-2 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2 sm:col-span-1">
            <div className="text-xs text-[var(--text-muted)]">预计编译成本</div>
            <div className="mt-1 font-mono text-lg font-semibold text-[var(--text-secondary)] tabular-nums">
              {formatSignedUsd(lab?.estimated_compiler_cost_usd ?? 0)}
            </div>
          </div>
        </div>

        {/* Strategy Comparison Table with explicit Data Source & Comparability (R2-P2-06) */}
        <div className="overflow-x-auto border-t border-[var(--border-subtle)] pt-3">
          <div className="mb-2 flex flex-wrap items-center justify-between gap-2 text-xs">
            <span className="font-semibold text-[var(--text-primary)]">策略实验观察与外推参考</span>
            <span className="text-[var(--text-muted)]">
              {lab?.note || '「当前策略」为 Dry-Run 实测，「深度压缩」为启发式外推预测，非独立多策略重放。'}
            </span>
          </div>
          <table className="w-full border-collapse text-left text-xs tabular-nums">
            <thead>
              <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)]">
                <th scope="col" className="px-3 py-2 font-medium">策略</th>
                <th scope="col" className="px-3 py-2 text-right font-medium">潜在节省率</th>
                <th scope="col" className="px-3 py-2 text-right font-medium">潜在节省 Token</th>
                <th scope="col" className="px-3 py-2 font-medium">数据来源</th>
                <th scope="col" className="px-3 py-2 font-medium">可比性</th>
                <th scope="col" className="px-3 py-2 text-right font-medium">估算开销</th>
                <th scope="col" className="px-3 py-2 text-right font-medium">估算编译费</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--border-subtle)]">
              {strategies.map((row) => {
                const comp = resolveComparabilityMeta(row);
                const isProjected = comp.kind === 'projected';
                const effectivePreset = row.effective_preset || activePreset;
                const displayLabel =
                  row.strategy === 'balanced' &&
                  row.label === '平衡模式' &&
                  effectivePreset &&
                  effectivePreset !== 'balanced'
                    ? `当前策略（${PRESET_LABEL[effectivePreset] || effectivePreset}）`
                    : row.label;

                return (
                  <tr
                    key={row.strategy}
                    data-comparability={comp.kind}
                    className={
                      isProjected
                        ? 'bg-[var(--bg-inset)]/60 text-[var(--text-muted)]'
                        : 'hover:bg-[var(--bg-surface-2)]'
                    }
                  >
                    <td
                      className={`px-3 py-2 font-medium ${
                        isProjected ? 'italic text-[var(--text-secondary)]' : 'text-[var(--text-primary)]'
                      }`}
                    >
                      {displayLabel}
                    </td>
                    <td
                      className={`px-3 py-2 text-right font-mono ${
                        isProjected ? 'italic text-[var(--text-muted)]' : 'text-[var(--status-warn)]'
                      }`}
                      title={isProjected ? '启发式外推估算，非独立实测' : undefined}
                    >
                      {isProjected ? `~${Number(row.potential_savings_rate_pct || 0).toFixed(1)}%` : `${Number(row.potential_savings_rate_pct || 0).toFixed(1)}%`}
                    </td>
                    <td className="px-3 py-2 text-right font-mono text-[var(--text-secondary)]">
                      {isProjected ? `~${formatExactTokens(row.potential_saved_tokens)}` : formatExactTokens(row.potential_saved_tokens)}
                    </td>
                    <td className="px-3 py-2 text-[var(--text-secondary)]">{comp.sourceLabel}</td>
                    <td className="px-3 py-2">
                      <StatusTag
                        tone={comp.tone}
                        label={comp.label}
                        className={isProjected ? 'border-dashed opacity-90' : ''}
                      />
                    </td>
                    <td className="px-3 py-2 text-right">
                      <StatusTag
                        tone={
                          row.estimated_overhead === 'low'
                            ? 'local'
                            : row.estimated_overhead === 'high'
                              ? 'degraded'
                              : 'info'
                        }
                        label={OVERHEAD_LABEL[row.estimated_overhead] || row.estimated_overhead}
                      />
                    </td>
                    <td className="px-3 py-2 text-right font-mono text-[var(--text-muted)]">
                      {formatSignedUsd(row.estimated_compiler_cost_usd)}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>

        {/* Observed Samples Drawer */}
        {showSamples && (
          <div className="space-y-2 border-t border-[var(--border-subtle)] pt-3">
            <div className="text-xs font-semibold text-[var(--text-primary)]">近期 Dry-Run 观察样本</div>
            {!lab?.recent_samples || lab.recent_samples.length === 0 ? (
              <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2 text-xs text-[var(--text-muted)]">
                暂无 Dry-Run 样本。开启 Dry-Run 后通过客户端发送请求即可收集测算样本。
              </div>
            ) : (
              <div className="overflow-x-auto rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)]">
                <table className="w-full border-collapse text-left font-mono text-xs tabular-nums">
                  <thead>
                    <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-muted)]">
                      <th scope="col" className="px-3 py-1.5 font-medium">时间</th>
                      <th scope="col" className="px-3 py-1.5 font-medium">客户端 / 协议</th>
                      <th scope="col" className="px-3 py-1.5 text-right font-medium">原始 → 候选</th>
                      <th scope="col" className="px-3 py-1.5 text-right font-medium">潜在节省</th>
                      <th scope="col" className="px-3 py-1.5 font-medium">说明</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-[var(--border-subtle)]">
                    {lab.recent_samples.map((s) => (
                      <tr key={s.id}>
                        <td className="px-3 py-1.5 text-[var(--text-muted)]">{s.timestamp}</td>
                        <td className="px-3 py-1.5 text-[var(--text-secondary)]">
                          {s.client_name || s.protocol}
                        </td>
                        <td className="px-3 py-1.5 text-right text-[var(--text-primary)]">
                          {formatExactTokens(s.orig_tokens)} → {formatExactTokens(s.candidate_tokens)}
                        </td>
                        <td className="px-3 py-1.5 text-right text-[var(--status-warn)]">
                          -{formatExactTokens(s.potential_saved_tokens)} ({s.savings_pct.toFixed(1)}%)
                        </td>
                        <td className="px-3 py-1.5 text-[var(--text-muted)]">{s.reason_label || s.reason_code}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        )}
      </div>
    </section>
  );
}
