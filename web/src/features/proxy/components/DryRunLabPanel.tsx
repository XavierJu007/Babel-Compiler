import { useState } from 'react';
import { FlaskConical, Play, RotateCcw, Square, Table2, Zap } from 'lucide-react';
import { apiClient } from '../../../api/client';
import type { DryRunLabResponse } from '../../../api/types';
import Button from '../../../components/ui/Button';
import StatusTag from '../../../components/ui/StatusTag';
import { useToast } from '../../../components/ui/ToastProvider';
import { useRuntime } from '../../../runtime/RuntimeContext';
import { useServerQuery } from '../../../runtime/useServerQuery';
import {
  formatDurationSeconds,
  formatExactTokens,
  formatSignedUsd,
} from '../../../shared/formatting/tokens';

export interface DryRunLabPanelProps {
  authRevision: number;
  refreshSignal?: number;
  onPolicyChanged?: () => void;
}

const OVERHEAD_LABEL: Record<string, string> = {
  low: '低',
  medium: '中',
  high: '高',
};

export default function DryRunLabPanel({
  authRevision,
  refreshSignal = 0,
  onPolicyChanged,
}: DryRunLabPanelProps) {
  const { pushToast } = useToast();
  const { isOffline, refreshHealth } = useRuntime();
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

  const runLabAction = async (action: 'start' | 'reset' | 'stop' | 'enable_compression', successMsg: string) => {
    setBusyAction(action);
    try {
      const res = await apiClient.mutateDryRunLab({ action });
      labQuery.setData(res.lab);
      pushToast({ title: successMsg, tone: action === 'enable_compression' ? 'ok' : 'info' });
      void refreshHealth();
      onPolicyChanged?.();
    } catch (err) {
      const msg = err instanceof Error ? err.message : '执行 Dry-Run 实验操作失败';
      pushToast({ title: 'Dry-Run 实验室操作失败', description: msg, tone: 'error' });
    } finally {
      setBusyAction(null);
    }
  };

  const strategies =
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
          },
          {
            strategy: 'balanced',
            label: '平衡模式',
            potential_saved_tokens: lab?.potential_saved_tokens ?? 0,
            potential_savings_rate_pct: lab?.potential_savings_rate_pct ?? 0,
            estimated_overhead: 'medium',
            estimated_compiler_cost_usd: lab?.estimated_compiler_cost_usd ?? 0,
          },
          {
            strategy: 'deep',
            label: '深度压缩',
            potential_saved_tokens: 0,
            potential_savings_rate_pct: 0,
            estimated_overhead: 'high',
            estimated_compiler_cost_usd: 0,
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
            tone={lab?.active ? 'warn' : 'neutral'}
            label={lab?.active ? '实验进行中（仅测算未改写）' : '实验待机'}
          />
          <span className="text-xs text-[var(--text-muted)]">
            实验估算结果 · 不计入已实现节省
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {lab?.active ? (
            <>
              <Button
                size="sm"
                variant="secondary"
                disabled={isOffline || busyAction !== null}
                loading={busyAction === 'stop'}
                onClick={() => void runLabAction('stop', '已结束当前 Dry-Run 实验')}
              >
                <Square className="h-3 w-3" aria-hidden="true" />
                <span>结束实验</span>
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
                onClick={() => void runLabAction('enable_compression', '已关闭 Dry-Run 并启用实时压缩')}
              >
                <Zap className="h-3.5 w-3.5" aria-hidden="true" />
                <span>启用压缩</span>
              </Button>
            </>
          ) : (
            <>
              <Button
                size="sm"
                variant="primary"
                disabled={isOffline || busyAction !== null}
                loading={busyAction === 'start'}
                onClick={() => void runLabAction('start', '已开启 Dry-Run 观察实验')}
              >
                <Play className="h-3 w-3" aria-hidden="true" />
                <span>开始 Dry-Run 实验</span>
              </Button>
              {(lab?.observed_requests ?? 0) > 0 && (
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
                    onClick={() => void runLabAction('reset', '已重置 Dry-Run 实验计数')}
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
          <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2 col-span-2 sm:col-span-1">
            <div className="text-xs text-[var(--text-muted)]">预计编译成本</div>
            <div className="mt-1 font-mono text-lg font-semibold text-[var(--text-secondary)] tabular-nums">
              {formatSignedUsd(lab?.estimated_compiler_cost_usd ?? 0)}
            </div>
          </div>
        </div>

        {/* Offline Strategy Comparison Table */}
        <div className="overflow-x-auto border-t border-[var(--border-subtle)] pt-3">
          <div className="mb-2 flex flex-wrap items-center justify-between gap-2 text-xs">
            <span className="font-semibold text-[var(--text-primary)]">策略离线测算对比</span>
            <span className="text-[var(--text-muted)]">
              {lab?.note || '以上为基于观察样本的实验模拟值，启用压缩前不会改写实际发往上游的 Prompt。'}
            </span>
          </div>
          <table className="w-full border-collapse text-left text-xs tabular-nums">
            <thead>
              <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)]">
                <th className="px-3 py-2 font-medium">策略</th>
                <th className="px-3 py-2 text-right font-medium">潜在节省率</th>
                <th className="px-3 py-2 text-right font-medium">潜在节省 Token</th>
                <th className="px-3 py-2 text-right font-medium">估算开销</th>
                <th className="px-3 py-2 text-right font-medium">估算编译费</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--border-subtle)]">
              {strategies.map((row) => (
                <tr key={row.strategy} className="hover:bg-[var(--bg-surface-2)]">
                  <td className="px-3 py-2 font-medium text-[var(--text-primary)]">{row.label}</td>
                  <td className="px-3 py-2 text-right font-mono text-[var(--status-warn)]">
                    {Number(row.potential_savings_rate_pct || 0).toFixed(1)}%
                  </td>
                  <td className="px-3 py-2 text-right font-mono text-[var(--text-secondary)]">
                    {formatExactTokens(row.potential_saved_tokens)}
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
              ))}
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
                      <th className="px-3 py-1.5 font-medium">时间</th>
                      <th className="px-3 py-1.5 font-medium">客户端 / 协议</th>
                      <th className="px-3 py-1.5 text-right font-medium">原始 → 候选</th>
                      <th className="px-3 py-1.5 text-right font-medium">潜在节省</th>
                      <th className="px-3 py-1.5 font-medium">说明</th>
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
