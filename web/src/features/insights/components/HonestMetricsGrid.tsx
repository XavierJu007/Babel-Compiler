import type {
  CompilerWorkbenchMetrics,
  DataCoverage,
  DryRunPotentialMetrics,
  NetSavingsLedgerSummary,
  ProxyActualMetrics,
  SavingsRange,
} from '../../../api/types';
import SpotlightCard from '../../../components/react-bits/SpotlightCard';
import StatusTag from '../../../components/ui/StatusTag';
import {
  formatCompactTokens,
  formatExactTokens,
  formatIncompleteNetLabel,
  formatMeteringPricingSource,
  formatMeteringTokenSource,
  formatPrecisionLabel,
  formatSignedUsd,
  getOperatingCostCompleteness,
} from '../../../shared/formatting/tokens';

export interface HonestMetricsGridProps {
  rangeLabel: string;
  range: SavingsRange;
  proxyActual: ProxyActualMetrics;
  compilerWorkbench: CompilerWorkbenchMetrics;
  dryRunPotential: DryRunPotentialMetrics;
  netSavings: NetSavingsLedgerSummary;
  coverage?: DataCoverage | null;
  stale?: boolean;
}

export default function HonestMetricsGrid({
  rangeLabel,
  proxyActual,
  compilerWorkbench,
  dryRunPotential,
  netSavings,
  coverage,
  stale = false,
}: HonestMetricsGridProps) {
  const precision = formatPrecisionLabel(netSavings.metering_precision);
  const mq = netSavings.metering_quality;
  const { incomplete: operatingCostIncomplete, unknownCalls: unknownOperatingCalls } =
    getOperatingCostCompleteness(netSavings);

  return (
    <div
      data-testid="honest-metrics-grid"
      className={`grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4 ${stale ? 'opacity-75' : ''}`}
    >
      {/* 1. 实际代理节省 (Proxy Actual — strictly adopted + upstream succeeded) */}
      <SpotlightCard>
        <div className="flex items-center justify-between gap-2">
          <span className="text-xs font-medium text-[var(--text-muted)]">实际代理节省</span>
          <StatusTag tone="ok" label="仅已采用代理" />
        </div>
        <div className="babel-kpi-hero mt-2 text-[var(--status-ok)]">
          {formatExactTokens(proxyActual.saved_tokens)}
        </div>
        <div className="mt-2 space-y-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
          <div className="flex items-center justify-between gap-2">
            <span>全量流量节省率</span>
            <strong className="text-[var(--accent-cyan)]">
              {proxyActual.full_traffic_savings_rate_pct.toFixed(1)}%
            </strong>
          </div>
          <div className="flex items-center justify-between gap-2">
            <span>命中后平均压缩率</span>
            <span className="text-[var(--text-secondary)]">
              {proxyActual.hit_only_compression_rate_pct.toFixed(1)}%
            </span>
          </div>
          <div className="flex items-center justify-between gap-2">
            <span>原文透传占比</span>
            <span className="text-[var(--text-secondary)]">
              {proxyActual.passthrough_ratio_pct.toFixed(1)}% ({proxyActual.passthrough_requests}/{proxyActual.requests})
            </span>
          </div>
          {coverage && coverage.total_proxy_requests > 0 && (
            <div className="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-1">
              <span>已计量覆盖</span>
              <span className={coverage.unmetered_requests > 0 ? 'text-[var(--status-warn)]' : 'text-[var(--status-ok)]'}>
                {coverage.metering_coverage_pct.toFixed(1)}% ({coverage.metered_requests}/{coverage.total_proxy_requests})
              </span>
            </div>
          )}
        </div>
      </SpotlightCard>

      {/* 2. 净成本节省 (Net Cost Savings — gross proxy saved - operating costs) */}
      <SpotlightCard>
        <div className="flex items-center justify-between gap-2">
          <span className="text-xs font-medium text-[var(--text-muted)]">净成本节省 ({rangeLabel})</span>
          <StatusTag tone={precision.tone} label={precision.label} />
        </div>
        <div
          className={`babel-kpi-hero mt-2 ${
            !netSavings.pricing_configured
              ? 'text-[var(--text-muted)]'
              : netSavings.net_saved_usd < 0
                ? 'text-[var(--status-error)]'
                : operatingCostIncomplete
                  ? 'text-[var(--status-warn)]'
                  : netSavings.net_saved_usd === 0
                    ? 'text-[var(--text-muted)]'
                    : 'text-[var(--status-ok)]'
          }`}
        >
          {netSavings.pricing_configured ? formatSignedUsd(netSavings.net_saved_usd) : '未设单价'}
        </div>
        {operatingCostIncomplete && (
          <div data-testid="honest-net-incomplete-warning" className="mt-1.5 space-y-1">
            <StatusTag tone="warn" label="上限估算 · 运营成本不完整" />
            <div className="text-xs leading-snug text-[var(--status-warn)]">
              {formatIncompleteNetLabel(unknownOperatingCalls)}
            </div>
          </div>
        )}
        <div className="mt-2 space-y-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
          <div className="flex items-center justify-between gap-2">
            <span>净成本降低</span>
            <strong
              className={
                netSavings.net_cost_reduction_pct < 0
                  ? 'text-[var(--status-error)]'
                  : 'text-[var(--text-primary)]'
              }
            >
              {netSavings.net_cost_reduction_pct.toFixed(1)}%
            </strong>
          </div>
          <div className="flex items-center justify-between gap-2">
            <span>编译成本占比</span>
            <span className="text-[var(--text-secondary)]">
              {netSavings.compiler_cost_ratio_pct.toFixed(1)}%
            </span>
          </div>
          <div className="flex items-center justify-between gap-2">
            <span className="shrink-0 whitespace-nowrap">价格口径</span>
            <span className={operatingCostIncomplete ? 'text-[var(--status-warn)]' : 'text-[var(--text-secondary)]'}>
              {mq
                ? formatMeteringPricingSource(mq.pricing)
                : netSavings.pricing_basis
                  ? formatMeteringPricingSource(netSavings.pricing_basis)
                  : netSavings.pricing_snapshot_applied
                    ? '请求时刻快照'
                    : '当前配置单价'}
            </span>
          </div>
          {mq && (
            <div className="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-1">
              <span className="shrink-0 whitespace-nowrap">Token 来源</span>
              <span className="truncate text-[var(--text-secondary)]">
                {formatMeteringTokenSource(mq.original)} → {formatMeteringTokenSource(mq.sent)}
              </span>
            </div>
          )}
        </div>
      </SpotlightCard>

      {/* 3. 编译台文本缩减 (Compiler Workbench — completely separated from proxy savings!) */}
      <SpotlightCard>
        <div className="flex items-center justify-between gap-2">
          <span className="text-xs font-medium text-[var(--text-muted)]">编译台文本缩减</span>
          <StatusTag tone="info" label="手动编译 · 非实省" />
        </div>
        <div className="babel-kpi-hero mt-2 text-[var(--accent-fg)]">
          {formatExactTokens(compilerWorkbench.reduced_tokens)}
        </div>
        <div className="mt-2 space-y-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
          <div className="flex items-center justify-between gap-2">
            <span>编译台平均缩减</span>
            <span className="text-[var(--text-secondary)]">
              {compilerWorkbench.avg_reduction_pct.toFixed(1)}%
            </span>
          </div>
          <div className="flex items-center justify-between gap-2">
            <span>原始 → 编译后</span>
            <span className="text-[var(--text-secondary)]">
              {formatCompactTokens(compilerWorkbench.orig_tokens)} →{' '}
              {formatCompactTokens(compilerWorkbench.compiled_tokens)}
            </span>
          </div>
          <div className="text-[var(--text-faint)]">
            共 {compilerWorkbench.events} 次手动编译，不计入代理节省
          </div>
        </div>
      </SpotlightCard>

      {/* 4. Dry-Run 潜在节省 (Dry-Run Potential — experimental estimate only) */}
      <SpotlightCard>
        <div className="flex items-center justify-between gap-2">
          <span className="text-xs font-medium text-[var(--text-muted)]">Dry-Run 潜在节省</span>
          <StatusTag tone="warn" label="仅测算未改写" />
        </div>
        <div className="babel-kpi-hero mt-2 text-[var(--status-warn)]">
          {formatExactTokens(dryRunPotential.potential_saved_tokens)}
        </div>
        <div className="mt-2 space-y-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
          <div className="flex items-center justify-between gap-2">
            <span>潜在节省率</span>
            <span className="text-[var(--status-warn)]">
              {dryRunPotential.potential_savings_rate_pct.toFixed(1)}%
            </span>
          </div>
          <div className="flex items-center justify-between gap-2">
            <span>观察 / 预计命中</span>
            <span className="text-[var(--text-secondary)]">
              {dryRunPotential.requests} / {dryRunPotential.would_adopt_requests}
            </span>
          </div>
          <div className="flex items-center justify-between gap-2">
            <span>估算编译费用</span>
            <span className="text-[var(--text-secondary)]">
              {formatSignedUsd(dryRunPotential.estimated_compiler_cost_usd)}
            </span>
          </div>
        </div>
      </SpotlightCard>
    </div>
  );
}
