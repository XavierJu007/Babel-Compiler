import { AlertTriangle, ShieldCheck } from 'lucide-react';
import type { NetSavingsLedgerSummary, ProxyROISummary } from '../../../api/types';
import Button from '../../../components/ui/Button';
import StatusTag from '../../../components/ui/StatusTag';
import {
  formatIncompleteNetLabel,
  formatMeteringPricingSource,
  formatMeteringSavingsSource,
  formatMeteringTokenSource,
  formatPrecisionLabel,
  formatSignedUsd,
  getOperatingCostCompleteness,
} from '../../../shared/formatting/tokens';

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

  const cb = ledger.cost_breakdown;
  const hasDetailedBreakdown = Boolean(cb);
  const syncCompileCost = Math.max(0, Number(cb?.sync_compile_usd) || 0);
  const asyncWarmupCost = Math.max(0, Number(cb?.async_warmup_usd) || 0);
  const fallbackCompileCost = Math.max(0, Number(cb?.fallback_compile_usd) || 0);
  const validatorBreakdownCost = Math.max(0, Number(cb?.validator_usd ?? validatorCost) || 0);
  const readerCost = Math.max(0, Number(cb?.reader_usd) || 0);
  const manualWorkbenchCost = Math.max(0, Number(cb?.manual_workbench_usd) || 0);
  const dryRunCost = Math.max(0, Number(cb?.dry_run_usd) || 0);
  const totalOperatingCost =
    typeof ledger.total_operating_cost_usd === 'number'
      ? Math.max(0, ledger.total_operating_cost_usd)
      : hasDetailedBreakdown
        ? syncCompileCost + asyncWarmupCost + fallbackCompileCost + validatorBreakdownCost + readerCost
        : compilerCost + validatorCost;

  const mq = ledger.metering_quality;
  const { incomplete: operatingCostIncomplete, unknownCalls: unknownOperatingCalls } =
    getOperatingCostCompleteness(ledger);
  const { incomplete: sessionOperatingIncomplete } = getOperatingCostCompleteness(sessionRoi);
  const pricingTagLabel = mq
    ? formatMeteringPricingSource(mq.pricing)
    : ledger.pricing_basis
      ? formatMeteringPricingSource(ledger.pricing_basis)
      : ledger.pricing_snapshot_applied
        ? '请求时刻价格快照'
        : '当前方案费率估算';
  const pricingTagTone =
    mq?.pricing === 'partial_unknown' || ledger.pricing_basis === 'partial_unknown' || operatingCostIncomplete
      ? 'warn'
      : mq?.pricing === 'model_snapshot' || (!mq && ledger.pricing_snapshot_applied)
        ? 'info'
        : mq?.pricing === 'mixed'
          ? 'warn'
          : 'neutral';

  return (
    <section
      aria-label="成本瀑布与净收益账本"
      data-testid="cost-waterfall-ledger"
      className="babel-hairline-panel overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex flex-wrap items-center gap-2">
          {operatingCostIncomplete ? (
            <AlertTriangle className="h-4 w-4 text-[var(--status-warn)]" aria-hidden="true" />
          ) : (
            <ShieldCheck className="h-4 w-4 text-[var(--status-ok)]" aria-hidden="true" />
          )}
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">
            真实成本账本（{rangeLabel}）
          </h2>
          <StatusTag tone={precision.tone} label={precision.label} />
          <StatusTag tone={pricingTagTone} label={pricingTagLabel} />
          {operatingCostIncomplete && (
            <StatusTag
              data-testid="ledger-incomplete-operating-cost-badge"
              tone="warn"
              label={
                unknownOperatingCalls > 0
                  ? `上限估算 · 不含 ${unknownOperatingCalls.toLocaleString()} 次未定价编译调用`
                  : '上限估算 · 运营成本不完整'
              }
            />
          )}
        </div>
        {(!ledger.pricing_configured || operatingCostIncomplete) && onOpenSettings && (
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

          {hasDetailedBreakdown ? (
            <div data-testid="cost-waterfall-breakdown" className="space-y-1.5">
              <div className="flex items-center justify-between py-0.5">
                <span className="text-[var(--text-secondary)]">同步编译成本</span>
                <span className="text-[var(--text-secondary)]">
                  {syncCompileCost > 0 ? `+${formatSignedUsd(syncCompileCost)}` : '$0.0000'}
                </span>
              </div>
              {asyncWarmupCost > 0 && (
                <div className="flex items-center justify-between py-0.5">
                  <span className="text-[var(--text-secondary)]">后台异步预热成本</span>
                  <span className="text-[var(--status-warn)]">+{formatSignedUsd(asyncWarmupCost)}</span>
                </div>
              )}
              {fallbackCompileCost > 0 && (
                <div className="flex items-center justify-between py-0.5">
                  <span className="text-[var(--text-secondary)]">备用模型编译成本</span>
                  <span className="text-[var(--text-secondary)]">+{formatSignedUsd(fallbackCompileCost)}</span>
                </div>
              )}
              <div className="flex items-center justify-between py-0.5">
                <span className="text-[var(--text-secondary)]">校验模型成本</span>
                <span className="text-[var(--text-secondary)]">
                  {validatorBreakdownCost > 0 ? `+${formatSignedUsd(validatorBreakdownCost)}` : '$0.0000'}
                </span>
              </div>
              {readerCost > 0 && (
                <div className="flex items-center justify-between py-0.5">
                  <span className="text-[var(--text-secondary)]">独立盲读阅读器成本</span>
                  <span className="text-[var(--text-secondary)]">+{formatSignedUsd(readerCost)}</span>
                </div>
              )}
              <div className="flex items-center justify-between border-t border-[var(--border-subtle)] pt-1 text-[var(--text-muted)]">
                <span>
                  代理运营成本合计
                  {operatingCostIncomplete ? '（部分未定价）' : ''}
                </span>
                <span>{totalOperatingCost > 0 ? `+${formatSignedUsd(totalOperatingCost)}` : '$0.0000'}</span>
              </div>
            </div>
          ) : (
            <>
              <div className="flex items-center justify-between py-1">
                <span className="text-[var(--text-secondary)]">
                  编译模型成本
                  {operatingCostIncomplete ? '（部分未定价）' : ''}
                </span>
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
            </>
          )}

          <div className="space-y-1.5 border-t border-[var(--border-strong)] pt-2.5">
            <div className="flex items-center justify-between gap-2 text-sm font-semibold">
              <span className={operatingCostIncomplete ? 'text-[var(--status-warn)]' : 'text-[var(--text-primary)]'}>
                {operatingCostIncomplete ? formatIncompleteNetLabel(unknownOperatingCalls) : '净节省'}
              </span>
              <span
                className={
                  netSaved < 0
                    ? 'text-[var(--status-error)]'
                    : operatingCostIncomplete
                      ? 'text-[var(--status-warn)]'
                      : 'text-[var(--status-ok)]'
                }
              >
                {formatSignedUsd(netSaved)}
              </span>
            </div>
            <div className="flex items-center justify-between text-xs">
              <span className="text-[var(--text-muted)]">
                {operatingCostIncomplete ? '净成本降低（上限估算）' : '净成本降低'}
              </span>
              <span
                className={`font-semibold ${
                  netReductionPct < 0
                    ? 'text-[var(--status-error)]'
                    : operatingCostIncomplete
                      ? 'text-[var(--status-warn)]'
                      : 'text-[var(--accent-cyan)]'
                }`}
              >
                {netReductionPct.toFixed(1)}%
              </span>
            </div>
            {operatingCostIncomplete && (
              <div
                data-testid="ledger-incomplete-operating-cost-warning"
                className="flex items-start gap-1.5 rounded-[4px] border border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] px-2.5 py-1.5 font-sans text-xs leading-relaxed text-[var(--status-warn)]"
              >
                <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                <span>
                  {unknownOperatingCalls > 0
                    ? `当前窗口存在 ${unknownOperatingCalls.toLocaleString()} 次未定价编译/校验调用，上方净节省仅为上限估算，不可视为完整已验证净收益。`
                    : '当前窗口存在未定价编译/校验调用，上方净节省仅为上限估算，不可视为完整已验证净收益。'}
                </span>
              </div>
            )}
          </div>
        </div>

        {/* Right: Attribution Guardrails, MeteringQuality & Reference Info */}
        <div className="space-y-3 bg-[var(--bg-inset)] p-4 text-xs lg:col-span-5">
          <div className="space-y-1">
            <div className="font-semibold text-[var(--text-primary)]">统计归因与口径声明</div>
            <p className="m-0 leading-relaxed text-[var(--text-secondary)]">
              净节省严格按「代理压缩毛节省 − 代理运营成本（同步编译、异步预热、备用、校验、阅读器）」核算，
              <strong>不把上游原本就会发生的 Prompt Cache 折扣错误归因于 Babel</strong>，且不包含手动编译台与 Dry-Run 实验开销。
            </p>
          </div>

          {mq && (
            <div
              data-testid="ledger-metering-quality"
              className="space-y-1.5 border-t border-[var(--border-subtle)] pt-2.5 font-mono"
            >
              <div className="font-sans font-medium text-[var(--text-primary)]">计量质量细分</div>
              <div className="grid grid-cols-2 gap-1.5 text-xs text-[var(--text-secondary)]">
                <div>原文：{formatMeteringTokenSource(mq.original)}</div>
                <div>发送：{formatMeteringTokenSource(mq.sent)}</div>
                <div>节省：{formatMeteringSavingsSource(mq.savings)}</div>
                <div>费率：{formatMeteringPricingSource(mq.pricing)}</div>
              </div>
            </div>
          )}

          <div className="grid grid-cols-2 gap-2 border-t border-[var(--border-subtle)] pt-2.5 font-mono tabular-nums">
            <div>
              <div className="text-[var(--text-muted)]">上游缓存优惠（参考项）</div>
              <div className="mt-0.5 text-[var(--status-cache)]">{formatSignedUsd(upstreamCacheSaved)}</div>
            </div>
            <div>
              <div className="text-[var(--text-muted)]">运营开销 / 代理毛省</div>
              <div className="mt-0.5 text-[var(--text-primary)]">
                {Number(ledger.compiler_cost_ratio_pct || 0).toFixed(1)}%
              </div>
            </div>
            {manualWorkbenchCost > 0 && (
              <div>
                <div className="text-[var(--text-muted)]">手动编译台开销（独立）</div>
                <div className="mt-0.5 text-[var(--text-secondary)]">{formatSignedUsd(manualWorkbenchCost)}</div>
              </div>
            )}
            {dryRunCost > 0 && (
              <div>
                <div className="text-[var(--text-muted)]">Dry-Run 实验开销（独立）</div>
                <div className="mt-0.5 text-[var(--status-warn)]">{formatSignedUsd(dryRunCost)}</div>
              </div>
            )}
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
                  <div
                    className={`mt-0.5 ${
                      sessionOperatingIncomplete ? 'text-[var(--status-warn)]' : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {sessionOperatingIncomplete
                      ? '运营成本未完整定价'
                      : sessionRoi.cost_break_even_reached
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
