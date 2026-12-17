import type { ProxyBreakdown } from '../../api/types';
import EmptyState from '../ui/EmptyState';
import { formatCompactTokens, formatExactTokens, formatSignedUsd } from './chartUtils';

export interface BreakdownTablesProps {
  breakdown?: ProxyBreakdown | null;
  consumerUsdPer1M?: number;
}

export default function BreakdownTables({ breakdown, consumerUsdPer1M = 0 }: BreakdownTablesProps) {
  const protocolEntries = Object.entries(breakdown?.by_protocol ?? {}).sort(
    (a, b) => (b[1]?.saved_tokens ?? 0) - (a[1]?.saved_tokens ?? 0),
  );
  const roleEntries = Object.entries(breakdown?.by_role ?? {}).sort(
    (a, b) => (b[1]?.saved_tokens ?? 0) - (a[1]?.saved_tokens ?? 0),
  );

  const totalProtoSaved = protocolEntries.reduce((acc, [, v]) => acc + Math.max(0, Number(v?.saved_tokens) || 0), 0);
  const maxRoleSaved = roleEntries.reduce((acc, [, v]) => Math.max(acc, v?.saved_tokens ?? 0), 0);

  return (
    <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
      {/* Protocol Breakdown */}
      <section aria-label="当前会话实时协议分布" className="babel-hairline-panel overflow-hidden">
        <div className="flex items-center justify-between border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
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
                {protocolEntries.map(([protocol, stat]) => {
                  const saved = Math.max(0, Number(stat?.saved_tokens) || 0);
                  const requests = Math.max(0, Number(stat?.requests) || 0);
                  const exactSaved = formatExactTokens(saved);
                  const compactSaved = formatCompactTokens(saved);
                  const showCompactParen = compactSaved !== exactSaved;
                  const sharePct = totalProtoSaved > 0 ? (saved / totalProtoSaved) * 100 : 0;
                  const barPct = totalProtoSaved > 0 && saved > 0 ? Math.max(4, sharePct) : 0;
                  return (
                    <tr key={protocol} className="hover:bg-[var(--bg-surface-2)]">
                      <td className="px-4 py-2.5 font-mono font-medium text-[var(--text-primary)]">
                        {protocol}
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
                            aria-label={`${protocol} 节省占比 ${sharePct.toFixed(1)}%`}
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

      {/* Role Breakdown */}
      <section aria-label="当前会话实时角色块分布" className="babel-hairline-panel overflow-hidden">
        <div className="flex items-center justify-between border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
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
                {roleEntries.map(([role, stat]) => {
                  const saved = Math.max(0, Number(stat?.saved_tokens) || 0);
                  const orig = Math.max(0, Number(stat?.orig_tokens) || 0);
                  const adoptedCount = Math.max(0, Number(stat?.adopted_count) || 0);
                  const ratioPct = orig > 0 ? (saved / orig) * 100 : 0;
                  const barPct = maxRoleSaved > 0 ? Math.max(4, (saved / maxRoleSaved) * 100) : 0;
                  return (
                    <tr key={role} className="hover:bg-[var(--bg-surface-2)]">
                      <td className="px-4 py-2.5 font-mono font-medium text-[var(--text-primary)]">
                        <div>{role}</div>
                        <div className="mt-1 h-1.5 w-24 overflow-hidden rounded-[2px] bg-[var(--bg-inset)]">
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
  );
}
