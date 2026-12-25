import { useState } from 'react';
import type { ProxyBreakdown, SavingsBreakdowns } from '../../../api/types';
import EmptyState from '../../../components/ui/EmptyState';
import StatusTag from '../../../components/ui/StatusTag';
import { formatStrategyLabel } from '../../../shared/formatting/strategies';
import {
  formatCompactTokens,
  formatExactTokens,
  formatSignedUsd,
  getOperatingCostCompleteness,
} from '../../../shared/formatting/tokens';

export const HISTORY_DRILLDOWN_STORAGE_KEY = 'babel:history_drilldown_filter';

export interface HistoryDrilldownPayload {
  protocol: string;
  query: string;
  label: string;
}

const RECOGNIZED_PROTOCOLS = new Set(['openai', 'anthropic', 'gemini', 'responses', 'compiler']);
const PLACEHOLDER_KEYS = new Set(['', 'unknown', '未标记', '未知', 'n/a', 'none', '-', '—']);

function isPlaceholderKey(raw: string): boolean {
  return PLACEHOLDER_KEYS.has(raw.trim().toLowerCase());
}

export function buildHistoryDrilldownPayload(
  dimension: 'client' | 'model' | 'protocol' | 'role' | 'protocol_role',
  rawKey: string,
): HistoryDrilldownPayload {
  const trimmed = String(rawKey || '').trim();
  const placeholder = isPlaceholderKey(trimmed);

  if (dimension === 'client') {
    return {
      protocol: '',
      query: placeholder ? '' : trimmed,
      label: `客户端 · ${trimmed || '未标记'}`,
    };
  }
  if (dimension === 'model') {
    return {
      protocol: '',
      query: placeholder ? '' : trimmed,
      label: `上游模型 · ${trimmed || '未标记'}`,
    };
  }

  if (trimmed.includes('/')) {
    const [head, ...rest] = trimmed.split('/');
    const headNorm = head.trim().toLowerCase();
    const tail = rest.join('/').trim();
    if (RECOGNIZED_PROTOCOLS.has(headNorm)) {
      return {
        protocol: headNorm,
        query: isPlaceholderKey(tail) ? '' : tail,
        label: `协议与角色 · ${trimmed}`,
      };
    }
    return {
      protocol: '',
      query: placeholder ? '' : trimmed,
      label: `协议与角色 · ${trimmed}`,
    };
  }

  const lower = trimmed.toLowerCase();
  if (RECOGNIZED_PROTOCOLS.has(lower)) {
    return {
      protocol: lower,
      query: '',
      label: `协议 · ${trimmed}`,
    };
  }

  return {
    protocol: '',
    query: placeholder ? '' : trimmed,
    label: dimension === 'role' ? `角色 · ${trimmed || '未标记'}` : `协议与角色 · ${trimmed || '未标记'}`,
  };
}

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
  onNavigate?: (tab: string) => void;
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
  onNavigate,
}: SavingsBreakdownPanelProps) {
  const [groupBy, setGroupBy] = useState<BreakdownGroupKey>('client');

  const triggerDrilldown = (
    dimension: 'client' | 'model' | 'protocol' | 'role' | 'protocol_role',
    rawKey: string,
  ) => {
    const payload = buildHistoryDrilldownPayload(dimension, rawKey);
    try {
      if (typeof sessionStorage !== 'undefined' && typeof sessionStorage.setItem === 'function') {
        sessionStorage.setItem(HISTORY_DRILLDOWN_STORAGE_KEY, JSON.stringify(payload));
      }
    } catch {
      // Ignore restricted sessionStorage contexts.
    }
    onNavigate?.('history');
  };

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

  const protocolEntries = Object.entries(liveBreakdown?.by_protocol ?? {}).sort(
    (a, b) => (b[1]?.saved_tokens ?? 0) - (a[1]?.saved_tokens ?? 0),
  );
  const roleEntries = Object.entries(liveBreakdown?.by_role ?? {}).sort(
    (a, b) => (b[1]?.saved_tokens ?? 0) - (a[1]?.saved_tokens ?? 0),
  );
  const totalProtoSaved = protocolEntries.reduce((acc, [, v]) => acc + Math.max(0, Number(v?.saved_tokens) || 0), 0);
  const maxRoleSaved = roleEntries.reduce((acc, [, v]) => Math.max(acc, v?.saved_tokens ?? 0), 0);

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

      <div className={groupBy === 'protocol_role' ? '' : 'p-4'}>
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
                    <tr
                      key={row.key}
                      onClick={(e) => {
                        const target = e.target as HTMLElement | null;
                        if (target?.closest('button, a')) return;
                        triggerDrilldown('client', row.key);
                      }}
                      className="group cursor-pointer transition-colors hover:bg-[var(--bg-surface-2)]"
                    >
                      <td className="px-2 py-1.5 font-medium text-[var(--text-primary)]">
                        <button
                          type="button"
                          onClick={() => triggerDrilldown('client', row.key)}
                          aria-label={`在历史记录中查看客户端 ${row.key}`}
                          className="inline-flex w-full items-center justify-between gap-2 rounded-[4px] px-1.5 py-0.5 text-left font-medium text-[var(--text-primary)] transition-colors hover:text-[var(--accent-fg)] focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-cyan)]"
                        >
                          <span className="truncate">{row.key}</span>
                          <span
                            aria-hidden="true"
                            className="shrink-0 text-xs text-[var(--accent-cyan)] opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100"
                          >
                            →
                          </span>
                        </button>
                      </td>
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
                    <tr
                      key={row.key}
                      onClick={(e) => {
                        const target = e.target as HTMLElement | null;
                        if (target?.closest('button, a')) return;
                        triggerDrilldown('model', row.key);
                      }}
                      className="group cursor-pointer transition-colors hover:bg-[var(--bg-surface-2)]"
                    >
                      <td className="px-2 py-1.5 font-medium text-[var(--text-primary)]">
                        <button
                          type="button"
                          onClick={() => triggerDrilldown('model', row.key)}
                          aria-label={`在历史记录中查看上游模型 ${row.key}`}
                          className="inline-flex w-full items-center justify-between gap-2 rounded-[4px] px-1.5 py-0.5 text-left font-medium text-[var(--text-primary)] transition-colors hover:text-[var(--accent-fg)] focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-cyan)]"
                        >
                          <span className="truncate">{row.key}</span>
                          <span
                            aria-hidden="true"
                            className="shrink-0 text-xs text-[var(--accent-cyan)] opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100"
                          >
                            →
                          </span>
                        </button>
                      </td>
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
          <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] font-mono text-xs tabular-nums sm:grid-cols-3 sm:divide-x sm:divide-y-0">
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
                  className="space-y-1.5 py-3 first:pt-0 last:pb-0 sm:px-4 sm:py-0 sm:first:pl-0 sm:last:pr-0"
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
          <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] font-mono text-xs tabular-nums sm:grid-cols-2 sm:divide-x sm:divide-y-0">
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
                  className="space-y-1.5 py-3 first:pt-0 last:pb-0 sm:px-4 sm:py-0 sm:first:pl-0 sm:last:pr-0"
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
          <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] lg:grid-cols-2 lg:divide-x lg:divide-y-0">
            {/* Protocol Breakdown with Drill-Down */}
            <section aria-label="当前会话实时协议分布" className="min-w-0">
              <div className="flex items-center justify-between border-b border-[var(--border-hairline)] px-4 py-2.5">
                <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">当前会话实时协议分布</h2>
                <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                  {protocolEntries.length} 个协议
                </span>
              </div>
              {protocolEntries.length === 0 ? (
                <div className="p-4">
                  <EmptyState
                    headingAs="h3"
                    title="暂无协议分布数据"
                    description="等待代理流量进入后自动汇总各协议请求数与节省 Token。"
                  />
                </div>
              ) : (
                <div className="overflow-x-auto">
                  <table className="w-full border-collapse text-left text-xs tabular-nums">
                    <thead>
                      <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-inset)] text-xs text-[var(--text-muted)]">
                        <th scope="col" className="px-4 py-2 font-medium">协议</th>
                        <th scope="col" className="px-4 py-2 text-right font-medium">请求数</th>
                        <th scope="col" className="px-4 py-2 text-right font-medium">已节省 Token</th>
                        <th scope="col" className="px-4 py-2 font-medium">占比</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[var(--border-subtle)]">
                      {protocolEntries.map(([protocolKey, stat]) => {
                        const saved = Math.max(0, Number(stat?.saved_tokens) || 0);
                        const requests = Math.max(0, Number(stat?.requests) || 0);
                        const exactSaved = formatExactTokens(saved);
                        const compactSaved = formatCompactTokens(saved);
                        const showCompactParen = compactSaved !== exactSaved;
                        const sharePct = totalProtoSaved > 0 ? (saved / totalProtoSaved) * 100 : 0;
                        const barPct = totalProtoSaved > 0 && saved > 0 ? Math.max(4, sharePct) : 0;
                        return (
                          <tr
                            key={protocolKey}
                            onClick={(e) => {
                              const target = e.target as HTMLElement | null;
                              if (target?.closest('button, a')) return;
                              triggerDrilldown('protocol_role', protocolKey);
                            }}
                            className="group cursor-pointer transition-colors hover:bg-[var(--bg-surface-2)]"
                          >
                            <td className="px-3 py-2 font-mono font-medium text-[var(--text-primary)]">
                              <button
                                type="button"
                                onClick={() => triggerDrilldown('protocol_role', protocolKey)}
                                aria-label={`在历史记录中查看协议 ${protocolKey}`}
                                className="inline-flex w-full items-center justify-between gap-2 rounded-[4px] px-1.5 py-0.5 text-left font-mono font-medium text-[var(--text-primary)] transition-colors hover:text-[var(--accent-fg)] focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-cyan)]"
                              >
                                <span className="truncate">{protocolKey}</span>
                                <span
                                  aria-hidden="true"
                                  className="shrink-0 text-xs text-[var(--accent-cyan)] opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100"
                                >
                                  →
                                </span>
                              </button>
                            </td>
                            <td className="px-4 py-2.5 text-right font-mono text-[var(--text-secondary)]">
                              {requests.toLocaleString()}
                            </td>
                            <td className="px-4 py-2.5 text-right font-mono text-[var(--status-ok)]">
                              {exactSaved}
                              {showCompactParen && ` (${compactSaved})`}
                              {consumerUsdPer1M > 0 && saved > 0 && (
                                <span className="ml-1.5 text-[var(--text-muted)]">
                                  {formatSignedUsd((saved * consumerUsdPer1M) / 1e6)}
                                </span>
                              )}
                            </td>
                            <td className="w-36 px-4 py-2.5">
                              <div className="flex items-center gap-2">
                                <div
                                  role="progressbar"
                                  aria-label={`${protocolKey} 节省占比 ${sharePct.toFixed(1)}%`}
                                  aria-valuenow={Number(sharePct.toFixed(1))}
                                  aria-valuemin={0}
                                  aria-valuemax={100}
                                  className="h-2 flex-1 overflow-hidden rounded-[2px] bg-[var(--bg-inset)]"
                                >
                                  <div
                                    className="h-full rounded-[2px] bg-[var(--accent-primary)]"
                                    style={{ width: `${barPct.toFixed(1)}%` }}
                                  />
                                </div>
                                <span className="w-11 shrink-0 text-right font-mono text-xs text-[var(--text-muted)] tabular-nums">
                                  {sharePct.toFixed(1)}%
                                </span>
                              </div>
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </section>

            {/* Role Breakdown with Drill-Down */}
            <section aria-label="当前会话实时角色块分布" className="min-w-0">
              <div className="flex items-center justify-between border-b border-[var(--border-hairline)] px-4 py-2.5">
                <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">当前会话实时角色块分布</h2>
                <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                  {roleEntries.length} 类角色
                </span>
              </div>
              {roleEntries.length === 0 ? (
                <div className="p-4">
                  <EmptyState
                    headingAs="h3"
                    title="暂无角色分布数据"
                    description="当 system、developer、tool 或 user 提示块被压缩采用后，将在此统计节省效率。"
                  />
                </div>
              ) : (
                <div className="overflow-x-auto">
                  <table className="w-full border-collapse text-left text-xs tabular-nums">
                    <thead>
                      <tr className="border-b border-[var(--border-hairline)] bg-[var(--bg-inset)] text-xs text-[var(--text-muted)]">
                        <th scope="col" className="px-4 py-2 font-medium">角色</th>
                        <th scope="col" className="px-4 py-2 text-right font-medium">采纳次数</th>
                        <th scope="col" className="px-4 py-2 text-right font-medium">节省 / 原始</th>
                        <th scope="col" className="px-4 py-2 text-right font-medium">节省率</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-[var(--border-subtle)]">
                      {roleEntries.map(([roleKey, stat]) => {
                        const saved = Math.max(0, Number(stat?.saved_tokens) || 0);
                        const orig = Math.max(0, Number(stat?.orig_tokens) || 0);
                        const adoptedCount = Math.max(0, Number(stat?.adopted_count) || 0);
                        const ratioPct = orig > 0 ? (saved / orig) * 100 : 0;
                        const barPct = maxRoleSaved > 0 ? Math.max(4, (saved / maxRoleSaved) * 100) : 0;
                        return (
                          <tr
                            key={roleKey}
                            onClick={(e) => {
                              const target = e.target as HTMLElement | null;
                              if (target?.closest('button, a')) return;
                              triggerDrilldown('role', roleKey);
                            }}
                            className="group cursor-pointer transition-colors hover:bg-[var(--bg-surface-2)]"
                          >
                            <td className="px-3 py-2 font-mono font-medium text-[var(--text-primary)]">
                              <button
                                type="button"
                                onClick={() => triggerDrilldown('role', roleKey)}
                                aria-label={`在历史记录中查看角色 ${roleKey}`}
                                className="inline-flex w-full items-center justify-between gap-2 rounded-[4px] px-1.5 py-0.5 text-left font-mono font-medium text-[var(--text-primary)] transition-colors hover:text-[var(--accent-fg)] focus:outline-none focus-visible:ring-2 focus-visible:ring-[var(--accent-cyan)]"
                              >
                                <span className="truncate">{roleKey}</span>
                                <span
                                  aria-hidden="true"
                                  className="shrink-0 text-xs text-[var(--accent-cyan)] opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100"
                                >
                                  →
                                </span>
                              </button>
                              <div className="mt-1 ml-1.5 h-1.5 w-24 overflow-hidden rounded-[2px] bg-[var(--bg-inset)]">
                                <div
                                  className="h-full rounded-[2px] bg-[var(--accent-cyan)]"
                                  style={{ width: `${barPct.toFixed(1)}%` }}
                                />
                              </div>
                            </td>
                            <td className="px-4 py-2.5 text-right font-mono text-[var(--text-secondary)]">
                              {adoptedCount.toLocaleString()}
                            </td>
                            <td className="px-4 py-2.5 text-right font-mono text-[var(--status-ok)]">
                              {formatCompactTokens(saved)} / {formatCompactTokens(orig)}
                            </td>
                            <td className="px-4 py-2.5 text-right font-mono text-[var(--text-primary)]">
                              {orig > 0 ? `${ratioPct.toFixed(1)}%` : '—'}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
          </div>
        )}
      </div>
    </section>
  );
}
