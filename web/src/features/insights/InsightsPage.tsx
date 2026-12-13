import { useMemo, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { apiClient } from '../../api/client';
import type {
  CompilerWorkbenchMetrics,
  DryRunPotentialMetrics,
  NetSavingsLedgerSummary,
  ProxyActualMetrics,
  SavingsRange,
  SavingsSeries,
} from '../../api/types';
import SavingsChart, { type SavingsChartMode } from '../../components/insights/SavingsChart';
import { clampNonNegative, formatExactTokens } from '../../components/insights/chartUtils';
import Button from '../../components/ui/Button';
import Skeleton from '../../components/ui/Skeleton';
import StatusTag from '../../components/ui/StatusTag';
import Tabs, { type TabItem } from '../../components/ui/Tabs';
import { useRuntime } from '../../runtime/RuntimeContext';
import { useServerQuery } from '../../runtime/useServerQuery';
import type { ViewProps } from '../proxy/ProxyPage';
import CostWaterfallLedger from './components/CostWaterfallLedger';
import HonestMetricsGrid from './components/HonestMetricsGrid';
import SavingsBreakdownPanel from './components/SavingsBreakdownPanel';
import WhyNotCompressedPanel from './components/WhyNotCompressedPanel';

const RANGE_TABS: TabItem<SavingsRange>[] = [
  { id: '1h', label: '1h' },
  { id: '24h', label: '24h' },
  { id: '7d', label: '7d' },
];

const RANGE_LABEL: Record<SavingsRange, string> = {
  '1h': '近 1 小时',
  '24h': '近 24 小时',
  '7d': '近 7 天',
};

export default function InsightsPage({ health: propHealth, authRevision, onNavigate }: ViewProps) {
  const runtime = useRuntime();
  const health = runtime.health ?? propHealth;
  const isOffline = runtime.isOffline;

  const [range, setRange] = useState<SavingsRange>('24h');
  const [chartMode, setChartMode] = useState<SavingsChartMode>('cumulative');

  const savingsQuery = useServerQuery<SavingsSeries>({
    queryFn: (signal) => apiClient.getSavings(range, signal),
    deps: [range, authRevision],
    pollIntervalMs: 30000,
    paused: isOffline,
  });

  const series = savingsQuery.data;
  const totals = series?.totals;
  const roi = health?.roi;
  const consumerUsdPer1M = clampNonNegative(health?.profile?.consumer_input_usd_per_1m);

  // Strictly separate the 4 independent metrics (P1-01) — never sum compile_saved into proxy_actual!
  const proxyActual = useMemo<ProxyActualMetrics>(() => {
    if (series?.proxy_actual) return series.proxy_actual;
    const proxySaved = clampNonNegative(totals?.proxy_saved);
    const totalOrig = clampNonNegative(totals?.proxy_orig ?? totals?.orig_tokens);
    const adoptedOrig = clampNonNegative(totals?.proxy_adopted_orig ?? totalOrig);
    const totalSent = Math.max(0, totalOrig - proxySaved);
    const fullRate = totalOrig > 0 ? (proxySaved / totalOrig) * 100 : 0;
    const hitRate =
      typeof totals?.hit_only_ratio_pct === 'number'
        ? totals.hit_only_ratio_pct
        : adoptedOrig > 0
          ? (proxySaved / adoptedOrig) * 100
          : 0;
    const reqs = clampNonNegative(health?.metrics?.requests_total ?? totals?.events);
    const adoptedReqs = clampNonNegative(health?.metrics?.adopted_total);
    const passReqs = clampNonNegative(health?.metrics?.passthrough_total);
    return {
      requests: reqs,
      adopted_requests: adoptedReqs,
      passthrough_requests: passReqs,
      total_orig_tokens: totalOrig,
      total_sent_tokens: totalSent,
      adopted_orig_tokens: adoptedOrig,
      saved_tokens: proxySaved,
      full_traffic_savings_rate_pct: fullRate,
      hit_only_compression_rate_pct: hitRate,
      passthrough_ratio_pct: reqs > 0 ? (passReqs / reqs) * 100 : 0,
    };
  }, [health?.metrics?.adopted_total, health?.metrics?.passthrough_total, health?.metrics?.requests_total, series?.proxy_actual, totals]);

  const compilerWorkbench = useMemo<CompilerWorkbenchMetrics>(() => {
    if (series?.compiler_workbench) return series.compiler_workbench;
    const reduced = clampNonNegative(totals?.compile_saved);
    const orig = clampNonNegative(totals?.compile_orig);
    const compiled = Math.max(0, orig - reduced);
    return {
      events: reduced > 0 ? 1 : 0,
      orig_tokens: orig,
      compiled_tokens: compiled,
      reduced_tokens: reduced,
      avg_reduction_pct: orig > 0 ? (reduced / orig) * 100 : 0,
    };
  }, [series?.compiler_workbench, totals]);

  const dryRunPotential = useMemo<DryRunPotentialMetrics>(() => {
    if (series?.dry_run_potential) return series.dry_run_potential;
    const dryOrig = clampNonNegative(totals?.dry_run_orig);
    const drySaved = clampNonNegative(totals?.dry_run_saved);
    return {
      requests: clampNonNegative(health?.metrics?.dry_run_total),
      would_adopt_requests: clampNonNegative(health?.metrics?.dry_run_would_adopt_total),
      orig_tokens: dryOrig,
      potential_saved_tokens: drySaved,
      potential_savings_rate_pct: dryOrig > 0 ? (drySaved / dryOrig) * 100 : 0,
      estimated_compiler_cost_usd: 0,
    };
  }, [health?.metrics?.dry_run_total, health?.metrics?.dry_run_would_adopt_total, series?.dry_run_potential, totals]);

  const netSavings = useMemo<NetSavingsLedgerSummary>(() => {
    if (series?.net_savings) return series.net_savings;
    const origCost = consumerUsdPer1M > 0 ? (proxyActual.total_orig_tokens * consumerUsdPer1M) / 1e6 : 0;
    const grossSaved =
      consumerUsdPer1M > 0
        ? (proxyActual.saved_tokens * consumerUsdPer1M) / 1e6
        : clampNonNegative(roi?.consumer_gross_saved_usd);
    const compCost = clampNonNegative(roi?.compiler_cost_usd);
    const valCost = clampNonNegative(roi?.validator_cost_usd);
    const netUsd = grossSaved - compCost - valCost;
    const pricingConfigured = Boolean(roi?.pricing_configured || consumerUsdPer1M > 0);
    return {
      original_estimated_cost_usd: origCost,
      proxy_gross_saved_usd: grossSaved,
      compiler_cost_usd: compCost,
      validator_cost_usd: valCost,
      net_saved_usd: pricingConfigured ? (roi?.net_saved_usd ?? netUsd) : 0,
      net_cost_reduction_pct: origCost > 0 ? (netUsd / origCost) * 100 : 0,
      compiler_cost_ratio_pct: grossSaved > 0 ? ((compCost + valCost) / grossSaved) * 100 : 0,
      upstream_cache_saved_usd: clampNonNegative(roi?.upstream_cache_saved_usd),
      metering_precision: roi?.metering_precision || roi?.measurement_kind || 'estimated',
      pricing_snapshot_applied: Boolean(roi?.pricing_snapshot_basis === 'request_time_ledger'),
      pricing_configured: pricingConfigured,
      currency: 'USD',
    };
  }, [consumerUsdPer1M, proxyActual.saved_tokens, proxyActual.total_orig_tokens, roi, series?.net_savings]);

  const sentWidthPct =
    proxyActual.total_orig_tokens > 0
      ? Math.max(0, Math.min(100, (proxyActual.total_sent_tokens / proxyActual.total_orig_tokens) * 100))
      : 0;
  const savedWidthPct = proxyActual.total_orig_tokens > 0 ? Math.max(0, 100 - sentWidthPct) : 0;

  return (
    <section className="space-y-4">
      {/* Header (crisp static H1, no DecryptedText scramble) */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">节省看板</h1>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            真实代理节省、净成本瀑布账本、未压缩原因分析与多维分组统计
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {savingsQuery.stale && <StatusTag tone="warn" label="数据已过期" />}
          <StatusTag
            tone="neutral"
            label={`计量编码 ${health?.profile?.token_encoding || 'estimate'}`}
          />
          <Button
            size="sm"
            variant="secondary"
            disabled={isOffline}
            onClick={() => void savingsQuery.refetch({ silent: false })}
          >
            <RefreshCw className="h-3 w-3" aria-hidden="true" />
            <span>刷新</span>
          </Button>
        </div>
      </div>

      {/* Range & Chart Controls */}
      <div className="babel-hairline-panel flex flex-wrap items-center justify-between gap-3 px-4 py-2">
        <Tabs
          items={RANGE_TABS}
          activeId={range}
          onChange={setRange}
          ariaLabel="统计时间窗口"
          layoutId="insights-range-tab"
          className="border-b-0"
        />

        <div
          role="group"
          aria-label="图表模式"
          className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
        >
          {(
            [
              { id: 'cumulative', label: '累计趋势' },
              { id: 'detail', label: '分桶明细' },
              { id: 'ratio', label: '压缩率 %' },
            ] as const
          ).map((opt) => {
            const active = chartMode === opt.id;
            return (
              <button
                key={opt.id}
                type="button"
                aria-pressed={active}
                onClick={() => setChartMode(opt.id)}
                className={[
                  'rounded-[4px] border px-2.5 py-1 text-xs font-medium transition-colors',
                  active
                    ? 'border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                    : 'border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                ].join(' ')}
              >
                {opt.label}
              </button>
            );
          })}
        </div>
      </div>

      {savingsQuery.error && !isOffline && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--status-error)] bg-[var(--status-error-tint)] px-3 py-2 text-xs text-[var(--status-error)]"
        >
          <span>{savingsQuery.isAuthError ? `管理接口需要鉴权：${savingsQuery.error}` : savingsQuery.error}</span>
          <Button size="sm" variant="secondary" onClick={() => void savingsQuery.refetch({ silent: false })}>
            重试
          </Button>
        </div>
      )}

      {/* 4 Strictly Separated Honest Metrics (P1-01) */}
      <HonestMetricsGrid
        rangeLabel={RANGE_LABEL[range]}
        range={range}
        proxyActual={proxyActual}
        compilerWorkbench={compilerWorkbench}
        dryRunPotential={dryRunPotential}
        netSavings={netSavings}
        stale={savingsQuery.stale}
      />

      {/* Full-Traffic Proxy Token Flow Bar */}
      <div className="babel-hairline-panel space-y-2 px-4 py-3">
        <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
          <span className="text-[var(--text-primary)]">
            {proxyActual.total_orig_tokens > 0
              ? `${RANGE_LABEL[range]}全部代理流量：原始 ${formatExactTokens(proxyActual.total_orig_tokens)} tokens，实际发送 ${formatExactTokens(proxyActual.total_sent_tokens)}，实际代理节省 ${formatExactTokens(proxyActual.saved_tokens)}（全量节省率 ${proxyActual.full_traffic_savings_rate_pct.toFixed(1)}% · 命中均压 ${proxyActual.hit_only_compression_rate_pct.toFixed(1)}%）`
              : `${RANGE_LABEL[range]}尚无代理流量记录`}
          </span>
          {dryRunPotential.potential_saved_tokens > 0 && (
            <span className="font-mono text-xs text-[var(--status-warn)] tabular-nums">
              另有 Dry-Run 测算潜在可省 {formatExactTokens(dryRunPotential.potential_saved_tokens)} tokens
            </span>
          )}
        </div>
        <div className="flex h-2.5 w-full overflow-hidden rounded-[2px] border border-[var(--border-hairline)] bg-[var(--bg-inset)]">
          <div
            className="h-full bg-[var(--accent-primary)] transition-[width] duration-300"
            style={{ width: `${sentWidthPct.toFixed(2)}%` }}
            title={`实际发送 ${formatExactTokens(proxyActual.total_sent_tokens)}`}
          />
          <div
            className="h-full bg-[var(--status-ok)] transition-[width] duration-300"
            style={{ width: `${savedWidthPct.toFixed(2)}%` }}
            title={`实际代理节省 ${formatExactTokens(proxyActual.saved_tokens)}`}
          />
        </div>
        {series?.note && <p className="m-0 text-xs text-[var(--text-muted)]">{series.note}</p>}
      </div>

      {/* Cost Waterfall Ledger (Audit Section 8.3) */}
      <CostWaterfallLedger
        rangeLabel={RANGE_LABEL[range]}
        ledger={netSavings}
        sessionRoi={roi}
        onOpenSettings={onNavigate ? () => onNavigate('settings') : undefined}
      />

      {/* Trend Chart */}
      <div
        id={`panel-${range}`}
        role="tabpanel"
        aria-labelledby={`tab-${range}`}
        className="babel-hairline-panel p-4"
      >
        {savingsQuery.loading && !series ? (
          <Skeleton lines={6} />
        ) : (
          <SavingsChart
            series={
              series ?? {
                range,
                step_seconds: 60,
                start: 0,
                end: 0,
                points: [],
                totals: {
                  orig_tokens: 0,
                  saved_tokens: 0,
                  ratio_pct: 0,
                  proxy_saved: 0,
                  compile_saved: 0,
                  dry_run_orig: 0,
                  dry_run_saved: 0,
                  events: 0,
                },
                note: '',
              }
            }
            mode={chartMode}
            range={range}
            consumerUsdPer1M={consumerUsdPer1M}
          />
        )}
      </div>

      {/* Why Not Compressed Distribution (Audit Section 8.2) */}
      <WhyNotCompressedPanel items={series?.why_not_compressed} />

      {/* Multi-Dimensional Breakdown Panel (Audit Section 8.3) */}
      <SavingsBreakdownPanel
        breakdowns={series?.breakdowns}
        liveBreakdown={health?.breakdown}
        consumerUsdPer1M={consumerUsdPer1M}
      />
    </section>
  );
}
