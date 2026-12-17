import { useState } from 'react';
import type { ProxyBreakdown, SavingsBreakdowns } from '../../../api/types';
import BreakdownTables from '../../../components/insights/BreakdownTables';
import EmptyState from '../../../components/ui/EmptyState';
import StatusTag from '../../../components/ui/StatusTag';
import { formatStrategyLabel } from '../../../shared/formatting/strategies';
import {
  formatCompactTokens,
  formatExactTokens,
  formatSignedUsd,
  getOperatingCostCompleteness,
} from '../../../shared/formatting/tokens';

export type BreakdownGroupKey =
  | 'client'
  | 'model'
  | 'strategy'
  | 'source'
  | 'cache'
  | 'protocol_role';

export interface SavingsBreakdownPanelProps {
  breakdowns?: SavingsBreakdowns | null;
  liveBreakdown?: ProxyBreakdown | null;
  consumerUsdPer1M?: number;
  totalNetSavedUsd?: number;
  operatingCostComplete?: boolean;
  unknownOperatingCostCalls?: number;
}

const GROUP_OPTIONS: Array<{ id: BreakdownGroupKey; label: string }> = [
  { id: 'client', label: '按客户端' },
  { id: 'model', label: '按上游模型' },
  { id: 'strategy', label: '按压缩策略' },
  { id: 'source', label: '本地 vs LLM' },
  { id: 'cache', label: '缓存命中 vs 重编译' },
  { id: 'protocol_role', label: '协议与角色' },
];

export default function SavingsBreakdownPanel({
  breakdowns,
  liveBreakdown,
  consumerUsdPer1M = 0,
  totalNetSavedUsd,
  operatingCostComplete,
  unknownOperatingCostCalls,
}: SavingsBreakdownPanelProps) {
  const [groupBy, setGroupBy] = useState<BreakdownGroupKey>('client');

  const { incomplete: operatingCostIncomplete, unknownCalls: unknownOperatingCalls } =
    getOperatingCostCompleteness({
      operating_cost_complete: operatingCostComplete,
      unknown_operating_cost_calls: unknownOperatingCostCalls,
    });
  const exactReq = breakdowns?.by_metering?.exact_requests ?? 0;
  const estReq = breakdowns?.by_metering?.estimated_requests ?? 0;
  const unattributedCost = Math.max(0, Number(breakdowns?.unattributed_operating_cost_usd) || 0);
  const clientRows = breakdowns?.by_client ?? [];
  const modelRows = breakdowns?.by_upstream_model ?? [];
  const clientNetSum = clientRows.reduce((acc, row) => acc + (Number(row.net_saved_usd) || 0), 0);
  const modelNetSum = modelRows.reduce((acc, row) => acc + (Number(row.net_saved_usd) || 0), 0);
  const clientReconciledNet =
    typeof totalNetSavedUsd === 'number' && Number.isFinite(totalNetSavedUsd)
      ? totalNetSavedUsd
      : clientNetSum - unattributedCost;
  const modelReconciledNet =
    typeof totalNetSavedUsd === 'number' && Number.isFinite(totalNetSavedUsd)
      ? totalNetSavedUsd
      : modelNetSum - unattributedCost;

  return (
    <section
      aria-label="多维成本与节省分组分析"
      data-testid="savings-breakdown-panel"
      className="babel-hairline-panel overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">多维分组分析</h2>
          {(exactReq > 0 || estReq > 0) && (
            <div className="flex items-center gap-1.5">
              <StatusTag tone="ok" label={`精确 ${exactReq}`} />
              <StatusTag tone="neutral" label={`估算 ${estReq}`} />
            </div>
          )}
          {operatingCostIncomplete && (
            <StatusTag
              data-testid="breakdown-incomplete-operating-cost-badge"
              tone="warn"
              label={
                unknownOperatingCalls > 0
                  ? `净节省上限 · 不含 ${unknownOperatingCalls.toLocaleString()} 次未定价调用`
                  : '净节省上限 · 运营成本不完整'
              }
            />
          )}
        </div>

        <div role="group" aria-label="分组维度选择" className="flex flex-wrap items-center gap-1">
          {GROUP_OPTIONS.map((opt) => {
            const active = groupBy === opt.id;
            return (
              <button
                key={opt.id}
                type="button"
                aria-pressed={active}
                onClick={() => setGroupBy(opt.id)}
                className={[
                  'rounded-[4px] border px-2 py-1 text-xs font-medium transition-colors',
                  active
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                    : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                ].join(' ')}
              >
                {opt.label}
              </button>
            );
          })}
        </div>
      </div>

      <div className="p-4">
        {groupBy === 'client' && (
          clientRows.length === 0 && unattributedCost <= 0 ? (
            <EmptyState headingAs="h3" title="暂无按客户端分组数据" description="收到代理请求后将按客户端来源自动聚合。" />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full border-collapse text-left font-mono text-xs tabular-nums">
                <thead>
                  <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)]">
                    <th scope="col" className="px-3 py-2 font-medium">客户端</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">请求 / 采用</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">原始 Token</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">已节省 Token</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">全量节省率</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">净节省</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border-subtle)]">
                  {clientRows.map((row) => (
                    <tr key={row.key} className="hover:bg-[var(--bg-surface-2)]">
                      <td className="px-3 py-2 font-medium text-[var(--text-primary)]">{row.key}</td>
                      <td className="px-3 py-2 text-right text-[var(--text-secondary)]">
                        {row.requests} / {row.adopted_requests}
                      </td>
                      <td className="px-3 py-2 text-right text-[var(--text-secondary)]">
                        {formatCompactTokens(row.orig_tokens)}
                      </td>
                      <td className="px-3 py-2 text-right text-[var(--status-ok)]">
                        {formatExactTokens(row.saved_tokens)}
                      </td>
                      <td className="px-3 py-2 text-right text-[var(--accent-cyan)]">
                        {row.savings_rate_pct.toFixed(1)}%
                      </td>
                      <td
                        className={`px-3 py-2 text-right ${
                          row.net_saved_usd < 0 ? 'text-[var(--status-error)]' : 'text-[var(--status-ok)]'
                        }`}
                      >
                        {formatSignedUsd(row.net_saved_usd)}
                      </td>
                    </tr>
                  ))}
                </tbody>
                {unattributedCost > 0 && (
                  <tfoot
                    data-testid="unattributed-cost-reconciliation"
                    className="border-t border-[var(--border-hairline)] bg-[var(--bg-inset)]"
                  >
                    <tr>
                      <td colSpan={5} className="px-3 py-2 font-sans text-[var(--status-warn)]">
                        未归属异步/失败开销
                        <span className="ml-2 text-xs text-[var(--text-muted)]">
                          后台预热、备用或失败上游等未归属至已完成请求的独立编译/校验费用
                        </span>
                      </td>
                      <td className="px-3 py-2 text-right font-medium text-[var(--status-error)]">
                        {formatSignedUsd(-unattributedCost)}
                      </td>
                    </tr>
                    <tr className="border-t border-[var(--border-subtle)] text-[var(--text-primary)]">
                      <td colSpan={5} className="px-3 py-2">
                        <span className="font-sans font-medium">对账合计</span>
                        <span className="ml-2 text-xs text-[var(--text-muted)]">
                          分组净节省之和 ({formatSignedUsd(clientNetSum)}) − 未归属开销 ({formatSignedUsd(unattributedCost)}) = 总净节省
                        </span>
                      </td>
                      <td
                        className={`px-3 py-2 text-right font-semibold ${
                          clientReconciledNet < 0 ? 'text-[var(--status-error)]' : 'text-[var(--status-ok)]'
                        }`}
                      >
                        {formatSignedUsd(clientReconciledNet)}
                      </td>
                    </tr>
                  </tfoot>
                )}
              </table>
            </div>
          )
        )}

        {groupBy === 'model' && (
          modelRows.length === 0 && unattributedCost <= 0 ? (
            <EmptyState headingAs="h3" title="暂无按上游模型分组数据" description="收到上游模型请求后将在此汇总各模型毛省与净省。" />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full border-collapse text-left font-mono text-xs tabular-nums">
                <thead>
                  <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)]">
                    <th scope="col" className="px-3 py-2 font-medium">上游模型</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">请求</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">节省 Token</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">节省率</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">毛省 / 开销</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">净节省</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border-subtle)]">
                  {modelRows.map((row) => (
                    <tr key={row.key} className="hover:bg-[var(--bg-surface-2)]">
                      <td className="px-3 py-2 font-medium text-[var(--text-primary)]">{row.key}</td>
                      <td className="px-3 py-2 text-right text-[var(--text-secondary)]">{row.requests}</td>
                      <td className="px-3 py-2 text-right text-[var(--status-ok)]">
                        {formatExactTokens(row.saved_tokens)}
                      </td>
                      <td className="px-3 py-2 text-right text-[var(--accent-cyan)]">
                        {row.savings_rate_pct.toFixed(1)}%
                      </td>
                      <td className="px-3 py-2 text-right text-[var(--text-muted)]">
                        {formatSignedUsd(row.gross_saved_usd)} / {formatSignedUsd(row.compiler_cost_usd + row.validator_cost_usd)}
                      </td>
                      <td
                        className={`px-3 py-2 text-right ${
                          row.net_saved_usd < 0 ? 'text-[var(--status-error)]' : 'text-[var(--status-ok)]'
                        }`}
                      >
                        {formatSignedUsd(row.net_saved_usd)}
                      </td>
                    </tr>
                  ))}
                </tbody>
                {unattributedCost > 0 && (
                  <tfoot
                    data-testid="unattributed-cost-reconciliation"
                    className="border-t border-[var(--border-hairline)] bg-[var(--bg-inset)]"
                  >
                    <tr>
                      <td colSpan={4} className="px-3 py-2 font-sans text-[var(--status-warn)]">
                        未归属异步/失败开销
                        <span className="ml-2 text-xs text-[var(--text-muted)]">
                          独立预热 / 备用 / 失败上游调用开销
                        </span>
                      </td>
                      <td className="px-3 py-2 text-right text-[var(--text-muted)]">
                        $0.0000 / {formatSignedUsd(unattributedCost)}
                      </td>
                      <td className="px-3 py-2 text-right font-medium text-[var(--status-error)]">
                        {formatSignedUsd(-unattributedCost)}
                      </td>
                    </tr>
                    <tr className="border-t border-[var(--border-subtle)] text-[var(--text-primary)]">
                      <td colSpan={5} className="px-3 py-2">
                        <span className="font-sans font-medium">对账合计</span>
                        <span className="ml-2 text-xs text-[var(--text-muted)]">
                          分组净节省之和 ({formatSignedUsd(modelNetSum)}) − 未归属开销 ({formatSignedUsd(unattributedCost)}) = 总净节省
                        </span>
                      </td>
                      <td
                        className={`px-3 py-2 text-right font-semibold ${
                          modelReconciledNet < 0 ? 'text-[var(--status-error)]' : 'text-[var(--status-ok)]'
                        }`}
                      >
                        {formatSignedUsd(modelReconciledNet)}
                      </td>
                    </tr>
                  </tfoot>
                )}
              </table>
            </div>
          )
        )}

        {groupBy === 'strategy' && (
          !breakdowns?.by_strategy || breakdowns.by_strategy.length === 0 ? (
            <EmptyState headingAs="h3" title="暂无策略分组数据" description="收到压缩事件后将按策略对比节省率。" />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full border-collapse text-left font-mono text-xs tabular-nums">
                <thead>
                  <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)]">
                    <th scope="col" className="px-3 py-2 font-medium">压缩策略</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">请求</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">原始 Token</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">节省 Token</th>
                    <th scope="col" className="px-3 py-2 text-right font-medium">节省率</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border-subtle)]">
                  {breakdowns.by_strategy.map((row) => (
                    <tr key={row.key} className="hover:bg-[var(--bg-surface-2)]">
                      <td className="px-3 py-2 font-sans font-medium text-[var(--text-primary)]" title={row.key}>
                        {formatStrategyLabel(row.key)}
                      </td>
                      <td className="px-3 py-2 text-right text-[var(--text-secondary)]">{row.requests}</td>
                      <td className="px-3 py-2 text-right text-[var(--text-secondary)]">
                        {formatExactTokens(row.orig_tokens)}
                      </td>
                      <td className="px-3 py-2 text-right text-[var(--status-ok)]">
                        {formatExactTokens(row.saved_tokens)}
                      </td>
                      <td className="px-3 py-2 text-right text-[var(--accent-cyan)]">
                        {row.savings_rate_pct.toFixed(1)}%
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )
        )}

        {groupBy === 'source' && (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3 font-mono text-xs tabular-nums">
            {[
              {
                label: '本地确定性压缩',
                tone: 'local' as const,
                stat: breakdowns?.by_compression_source?.local,
              },
              {
                label: 'LLM 语义编译',
                tone: 'ok' as const,
                stat: breakdowns?.by_compression_source?.llm,
              },
              {
                label: '原文透传 / 未压缩',
                tone: 'neutral' as const,
                stat: breakdowns?.by_compression_source?.passthrough,
              },
            ].map((item) => {
              const req = item.stat?.requests ?? 0;
              const orig = item.stat?.orig_tokens ?? 0;
              const saved = item.stat?.saved_tokens ?? 0;
              const pct = orig > 0 ? (saved / orig) * 100 : 0;
              return (
                <div
                  key={item.label}
                  className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 space-y-1.5"
                >
                  <StatusTag tone={item.tone} label={item.label} />
                  <div className="text-lg font-semibold text-[var(--text-primary)]">
                    {formatExactTokens(saved)} tok
                  </div>
                  <div className="text-[var(--text-muted)]">
                    请求 {req} · 原始 {formatCompactTokens(orig)} · 节省 {pct.toFixed(1)}%
                  </div>
                </div>
              );
            })}
          </div>
        )}

        {groupBy === 'cache' && (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 font-mono text-xs tabular-nums">
            {[
              {
                label: '缓存命中复用 (0 编译开销)',
                tone: 'cache' as const,
                stat: breakdowns?.by_cache_status?.cache_hit,
              },
              {
                label: '首次编译 / 重新编译',
                tone: 'info' as const,
                stat: breakdowns?.by_cache_status?.recompiled,
              },
            ].map((item) => {
              const req = item.stat?.requests ?? 0;
              const orig = item.stat?.orig_tokens ?? 0;
              const saved = item.stat?.saved_tokens ?? 0;
              const pct = orig > 0 ? (saved / orig) * 100 : 0;
              return (
                <div
                  key={item.label}
                  className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 space-y-1.5"
                >
                  <StatusTag tone={item.tone} label={item.label} />
                  <div className="text-lg font-semibold text-[var(--text-primary)]">
                    {formatExactTokens(saved)} tok
                  </div>
                  <div className="text-[var(--text-muted)]">
                    请求 {req} · 原始 {formatCompactTokens(orig)} · 压缩率 {pct.toFixed(1)}%
                  </div>
                </div>
              );
            })}
          </div>
        )}

        {groupBy === 'protocol_role' && (
          <BreakdownTables breakdown={liveBreakdown} consumerUsdPer1M={consumerUsdPer1M} />
        )}
      </div>
    </section>
  );
}
