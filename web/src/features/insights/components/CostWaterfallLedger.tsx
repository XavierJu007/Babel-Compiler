import { ShieldCheck } from 'lucide-react';
import type { NetSavingsLedgerSummary, ProxyROISummary } from '../../../api/types';
import Button from '../../../components/ui/Button';
import StatusTag from '../../../components/ui/StatusTag';
import { formatPrecisionLabel, formatSignedUsd } from '../../../shared/formatting/tokens';

export interface CostWaterfallLedgerProps {
  rangeLabel: string;
  ledger: NetSavingsLedgerSummary;
  sessionRoi?: ProxyROISummary | null;
  onOpenSettings?: () => void;
}

export default function CostWaterfallLedger({
  rangeLabel,
  ledger,
  sessionRoi,
  onOpenSettings,
}: CostWaterfallLedgerProps) {
  const precision = formatPrecisionLabel(ledger.metering_precision);

  const origCost = Math.max(0, Number(ledger.original_estimated_cost_usd) || 0);
  const grossSaved = Math.max(0, Number(ledger.proxy_gross_saved_usd) || 0);
  const compilerCost = Math.max(0, Number(ledger.compiler_cost_usd) || 0);
  const validatorCost = Math.max(0, Number(ledger.validator_cost_usd) || 0);
  const netSaved = Number(ledger.net_saved_usd) || 0;
  const netReductionPct = Number(ledger.net_cost_reduction_pct) || 0;
  const upstreamCacheSaved = Math.max(0, Number(ledger.upstream_cache_saved_usd) || 0);

  return (
    <section
      aria-label="成本瀑布与净收益账本"
      data-testid="cost-waterfall-ledger"
      className="babel-hairline-panel overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex flex-wrap items-center gap-2">
          <ShieldCheck className="h-4 w-4 text-[var(--status-ok)]" aria-hidden="true" />
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">
            真实成本账本（{rangeLabel}）
          </h2>
          <StatusTag tone={precision.tone} label={precision.label} />
          <StatusTag
            tone={ledger.pricing_snapshot_applied ? 'info' : 'neutral'}
            label={ledger.pricing_snapshot_applied ? '请求时刻价格快照' : '当前方案费率估算'}
          />
        </div>
        {!ledger.pricing_configured && onOpenSettings && (
          <Button size="sm" variant="secondary" onClick={onOpenSettings}>
            配置模型单价
          </Button>
        )}
      </div>

      <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] lg:grid-cols-12 lg:divide-x lg:divide-y-0">
        {/* Left: Cost Waterfall */}
        <div className="space-y-2 p-4 font-mono text-xs tabular-nums lg:col-span-7">
          <div className="flex items-center justify-between py-1">
            <span className="text-[var(--text-secondary)]">原始输入估算成本</span>
            <span className="text-[var(--text-primary)]">{formatSignedUsd(origCost)}</span>
          </div>
          <div className="flex items-center justify-between py-1">
            <span className="text-[var(--text-secondary)]">代理压缩减少（已采用且上游成功）</span>
            <span className="text-[var(--status-ok)]">
              {grossSaved > 0 ? `-${formatSignedUsd(grossSaved)}` : '$0.0000'}
            </span>
          </div>
          <div className="flex items-center justify-between py-1">
            <span className="text-[var(--text-secondary)]">编译模型成本</span>
            <span className="text-[var(--text-secondary)]">
              {compilerCost > 0 ? `+${formatSignedUsd(compilerCost)}` : '$0.0000'}
            </span>
          </div>
          <div className="flex items-center justify-between py-1">
            <span className="text-[var(--text-secondary)]">校验模型成本</span>
            <span className="text-[var(--text-secondary)]">
              {validatorCost > 0 ? `+${formatSignedUsd(validatorCost)}` : '$0.0000'}
            </span>
          </div>

          <div className="border-t border-[var(--border-strong)] pt-2.5 space-y-1.5">
            <div className="flex items-center justify-between text-sm font-semibold">
              <span className="text-[var(--text-primary)]">净节省</span>
              <span className={netSaved < 0 ? 'text-[var(--status-error)]' : 'text-[var(--status-ok)]'}>
                {formatSignedUsd(netSaved)}
              </span>
            </div>
            <div className="flex items-center justify-between text-xs">
              <span className="text-[var(--text-muted)]">净成本降低</span>
              <span className="font-semibold text-[var(--accent-cyan)]">{netReductionPct.toFixed(1)}%</span>
            </div>
          </div>
        </div>

        {/* Right: Attribution Guardrails & Reference Info */}
        <div className="space-y-3 bg-[var(--bg-inset)] p-4 text-xs lg:col-span-5">
          <div className="space-y-1">
            <div className="font-semibold text-[var(--text-primary)]">统计归因与口径声明</div>
            <p className="m-0 leading-relaxed text-[var(--text-secondary)]">
              净节省严格按「代理压缩毛节省 − 编译成本 − 校验成本」核算，<strong>不把上游原本就会发生的 Prompt Cache 折扣错误归因于 Babel</strong>，且不包含手动编译台与 Dry-Run 实验数据。
            </p>
          </div>

          <div className="grid grid-cols-2 gap-2 border-t border-[var(--border-subtle)] pt-2.5 font-mono tabular-nums">
            <div>
              <div className="text-[var(--text-muted)]">上游缓存优惠（参考项）</div>
              <div className="mt-0.5 text-[var(--status-cache)]">{formatSignedUsd(upstreamCacheSaved)}</div>
            </div>
            <div>
              <div className="text-[var(--text-muted)]">编译开销 / 代理毛省</div>
              <div className="mt-0.5 text-[var(--text-primary)]">
                {Number(ledger.compiler_cost_ratio_pct || 0).toFixed(1)}%
              </div>
            </div>
            {sessionRoi && (
              <>
                <div>
                  <div className="text-[var(--text-muted)]">会话 ROI 倍数</div>
                  <div className="mt-0.5 text-[var(--text-primary)]">
                    {typeof sessionRoi.roi_multiple === 'number' ? `${sessionRoi.roi_multiple.toFixed(2)}x` : '—'}
                  </div>
                </div>
                <div>
                  <div className="text-[var(--text-muted)]">盈亏平衡状态</div>
                  <div className="mt-0.5 text-[var(--text-secondary)]">
                    {sessionRoi.cost_break_even_reached
                      ? '已达成本正收益'
                      : sessionRoi.break_even_reached
                        ? 'Token 净正收益'
                        : '观察积累中'}
                  </div>
                </div>
              </>
            )}
          </div>
        </div>
      </div>
    </section>
  );
}
