import { useMemo, useState } from 'react';
import { AlertTriangle, Download, FileText, Info, Loader2, RefreshCw } from 'lucide-react';
import { apiClient, redactDiagnosticText } from '../../api/client';
import type {
  CompilerWorkbenchMetrics,
  DataCoverage,
  DryRunPotentialMetrics,
  NetSavingsLedgerSummary,
  ProxyActualMetrics,
  ProxyBreakdown,
  SavingsRange,
  SavingsSeries,
  SessionReport,
  XRayReport,
} from '../../api/types';
import { escapeCSVCell } from '../../components/history/exportUtils';
import ContextXRayPanel from '../../components/insights/ContextXRayPanel';
import SavingsChart, { type SavingsChartMode } from '../../components/insights/SavingsChart';
import SessionTimelinePanel from '../../components/insights/SessionTimelinePanel';
import { clampNonNegative, formatExactTokens } from '../../components/insights/chartUtils';
import { triggerBlobDownload } from '../../components/proxy/formatters';
import Button from '../../components/ui/Button';
import Skeleton from '../../components/ui/Skeleton';
import StatusTag from '../../components/ui/StatusTag';
import Tabs, { type TabItem } from '../../components/ui/Tabs';
import { useToast } from '../../components/ui/ToastProvider';
import { useRuntime } from '../../runtime/RuntimeContext';
import { useServerQuery } from '../../runtime/useServerQuery';
import type { ViewProps } from '../proxy/ProxyPage';
import CostWaterfallLedger from './components/CostWaterfallLedger';
import HonestMetricsGrid from './components/HonestMetricsGrid';
import SavingsBreakdownPanel from './components/SavingsBreakdownPanel';
import WhyNotCompressedPanel from './components/WhyNotCompressedPanel';

export interface ProtocolRoleExportRow {
  kind: 'protocol' | 'role';
  key: string;
  requests?: number;
  adopted_count?: number;
  orig_tokens?: number;
  saved_tokens: number;
}

export interface InsightsLedgerExportInput {
  range: SavingsRange | string;
  series: SavingsSeries;
  netSavings: NetSavingsLedgerSummary;
  proxyActual: ProxyActualMetrics;
  compilerWorkbench: CompilerWorkbenchMetrics;
  dryRunPotential: DryRunPotentialMetrics;
  coverage: DataCoverage | null;
  liveBreakdown?: ProxyBreakdown | null;
}

function finiteNumber(value: unknown, fallback = 0): number {
  const n = typeof value === 'number' ? value : Number(value);
  return Number.isFinite(n) ? n : fallback;
}

function finiteNonNegative(value: unknown): number {
  return Math.max(0, finiteNumber(value, 0));
}

function buildProtocolRoleExportRows(liveBreakdown?: ProxyBreakdown | null): ProtocolRoleExportRow[] {
  const rows: ProtocolRoleExportRow[] = [];
  const protocols = Object.entries(liveBreakdown?.by_protocol ?? {}).sort(
    (a, b) => finiteNonNegative(b[1]?.saved_tokens) - finiteNonNegative(a[1]?.saved_tokens),
  );
  for (const [key, stat] of protocols) {
    rows.push({
      kind: 'protocol',
      key,
      requests: finiteNonNegative(stat?.requests),
      saved_tokens: finiteNonNegative(stat?.saved_tokens),
    });
  }
  const roles = Object.entries(liveBreakdown?.by_role ?? {}).sort(
    (a, b) => finiteNonNegative(b[1]?.saved_tokens) - finiteNonNegative(a[1]?.saved_tokens),
  );
  for (const [key, stat] of roles) {
    rows.push({
      kind: 'role',
      key,
      adopted_count: finiteNonNegative(stat?.adopted_count),
      orig_tokens: finiteNonNegative(stat?.orig_tokens),
      saved_tokens: finiteNonNegative(stat?.saved_tokens),
    });
  }
  return rows;
}

function safeLedgerCSVCell(value: unknown): string {
  if (value === null || value === undefined) return '';
  if (typeof value === 'number') {
    return Number.isFinite(value) ? escapeCSVCell(value) : '';
  }
  if (typeof value === 'string') {
    return escapeCSVCell(redactDiagnosticText(value));
  }
  return escapeCSVCell(value);
}

export function buildInsightsLedgerJSON(input: InsightsLedgerExportInput): string {
  const {
    range,
    series,
    netSavings,
    proxyActual,
    compilerWorkbench,
    dryRunPotential,
    coverage,
    liveBreakdown,
  } = input;

  const byProtocolRole = buildProtocolRoleExportRows(liveBreakdown);
  const payload = {
    exported_at: new Date().toISOString(),
    range,
    ledger: {
      net_savings: netSavings,
      coverage,
      why_not_compressed: series.why_not_compressed ?? [],
      breakdowns: {
        ...(series.breakdowns ?? {}),
        by_protocol_role: byProtocolRole,
      },
    },
    savings: {
      proxy_actual: proxyActual,
      compiler_workbench: compilerWorkbench,
      dry_run_potential: dryRunPotential,
      totals: series.totals,
      series: {
        range: series.range,
        step_seconds: series.step_seconds,
        start: series.start,
        end: series.end,
        points: series.points ?? [],
        note: series.note ?? '',
      },
    },
  };

  return JSON.stringify(
    payload,
    (_key, value) => (typeof value === 'string' ? redactDiagnosticText(value) : value),
    2,
  );
}

export function buildInsightsLedgerCSV(input: InsightsLedgerExportInput): string {
  const {
    range,
    series,
    netSavings,
    proxyActual,
    compilerWorkbench,
    dryRunPotential,
    coverage,
    liveBreakdown,
  } = input;

  const header = [
    'section',
    'key',
    'label',
    'requests',
    'adopted_requests',
    'orig_tokens',
    'saved_tokens',
    'rate_pct',
    'gross_saved_usd',
    'operating_cost_usd',
    'net_saved_usd',
    'detail',
  ];

  const rows: string[] = [header.join(',')];
  const pushRow = (cells: Array<unknown>) => {
    rows.push(cells.map(safeLedgerCSVCell).join(','));
  };

  const totalOperatingUsd = Number.isFinite(netSavings.total_operating_cost_usd)
    ? Math.max(0, netSavings.total_operating_cost_usd as number)
    : finiteNonNegative(netSavings.compiler_cost_usd) + finiteNonNegative(netSavings.validator_cost_usd);

  // Summary metrics (net_savings & separated token metrics)
  pushRow([
    'summary',
    'net_savings',
    `净节省账本 (${range})`,
    proxyActual.requests,
    proxyActual.adopted_requests,
    proxyActual.total_orig_tokens,
    proxyActual.saved_tokens,
    finiteNumber(netSavings.net_cost_reduction_pct).toFixed(2),
    finiteNumber(netSavings.proxy_gross_saved_usd).toFixed(6),
    totalOperatingUsd.toFixed(6),
    finiteNumber(netSavings.net_saved_usd).toFixed(6),
    `precision=${netSavings.metering_precision || 'estimated'};currency=${netSavings.currency || 'USD'};orig_cost_usd=${finiteNumber(netSavings.original_estimated_cost_usd).toFixed(6)}`,
  ]);
  pushRow([
    'summary',
    'proxy_actual',
    '实际代理节省',
    proxyActual.requests,
    proxyActual.adopted_requests,
    proxyActual.total_orig_tokens,
    proxyActual.saved_tokens,
    finiteNumber(proxyActual.full_traffic_savings_rate_pct).toFixed(2),
    '',
    '',
    '',
    `hit_only_pct=${finiteNumber(proxyActual.hit_only_compression_rate_pct).toFixed(2)};passthrough_requests=${finiteNonNegative(proxyActual.passthrough_requests)}`,
  ]);
  pushRow([
    'summary',
    'compiler_workbench',
    '编译台文本缩减',
    compilerWorkbench.events,
    '',
    compilerWorkbench.orig_tokens,
    compilerWorkbench.reduced_tokens,
    finiteNumber(compilerWorkbench.avg_reduction_pct).toFixed(2),
    '',
    '',
    '',
    'independent_from_proxy_actual',
  ]);
  pushRow([
    'summary',
    'dry_run_potential',
    'Dry-Run 潜在节省',
    dryRunPotential.requests,
    dryRunPotential.would_adopt_requests,
    dryRunPotential.orig_tokens,
    dryRunPotential.potential_saved_tokens,
    finiteNumber(dryRunPotential.potential_savings_rate_pct).toFixed(2),
    '',
    finiteNumber(dryRunPotential.estimated_compiler_cost_usd).toFixed(6),
    '',
    'observation_only',
  ]);
  pushRow([
    'summary',
    'upstream_cache_saved_usd',
    '上游缓存优惠（参考项）',
    '',
    '',
    '',
    '',
    '',
    finiteNumber(netSavings.upstream_cache_saved_usd).toFixed(6),
    '',
    '',
    'not_attributed_to_babel_net_savings',
  ]);

  // Coverage
  if (coverage) {
    pushRow([
      'coverage',
      'metering_coverage',
      '计量覆盖率',
      coverage.total_proxy_requests,
      coverage.metered_requests,
      '',
      '',
      finiteNumber(coverage.metering_coverage_pct).toFixed(2),
      '',
      '',
      '',
      `unmetered=${finiteNonNegative(coverage.unmetered_requests)};complete=${coverage.complete};legacy_v1=${coverage.contains_legacy_v1_data};dropped=${finiteNonNegative(coverage.dropped_entries)}`,
    ]);
  }

  // Why not compressed
  for (const item of series.why_not_compressed ?? []) {
    pushRow([
      'why_not_compressed',
      item.code,
      item.label,
      item.count,
      '',
      item.orig_tokens,
      0,
      finiteNumber(item.share_pct).toFixed(2),
      '',
      '',
      '',
      '',
    ]);
  }

  // Breakdowns: by_upstream_model
  for (const row of series.breakdowns?.by_upstream_model ?? []) {
    const opCost = finiteNumber(row.compiler_cost_usd) + finiteNumber(row.validator_cost_usd);
    pushRow([
      'by_upstream_model',
      row.key,
      '上游模型',
      row.requests,
      row.adopted_requests,
      row.orig_tokens,
      row.saved_tokens,
      finiteNumber(row.savings_rate_pct).toFixed(2),
      finiteNumber(row.gross_saved_usd).toFixed(6),
      opCost.toFixed(6),
      finiteNumber(row.net_saved_usd).toFixed(6),
      '',
    ]);
  }

  // Breakdowns: by_client
  for (const row of series.breakdowns?.by_client ?? []) {
    pushRow([
      'by_client',
      row.key,
      '客户端',
      row.requests,
      row.adopted_requests,
      row.orig_tokens,
      row.saved_tokens,
      finiteNumber(row.savings_rate_pct).toFixed(2),
      '',
      '',
      finiteNumber(row.net_saved_usd).toFixed(6),
      '',
    ]);
  }

  // Breakdowns: by_strategy
  for (const row of series.breakdowns?.by_strategy ?? []) {
    pushRow([
      'by_strategy',
      row.key,
      '压缩策略',
      row.requests,
      '',
      row.orig_tokens,
      row.saved_tokens,
      finiteNumber(row.savings_rate_pct).toFixed(2),
      '',
      '',
      '',
      '',
    ]);
  }

  // Breakdowns: by_protocol_role
  for (const row of buildProtocolRoleExportRows(liveBreakdown)) {
    const ratePct =
      row.kind === 'role' && row.orig_tokens && row.orig_tokens > 0
        ? finiteNumber((row.saved_tokens / row.orig_tokens) * 100).toFixed(2)
        : '';
    pushRow([
      'by_protocol_role',
      row.key,
      row.kind === 'protocol' ? '协议' : '角色',
      row.requests ?? '',
      row.adopted_count ?? '',
      row.orig_tokens ?? '',
      row.saved_tokens,
      ratePct,
      '',
      '',
      '',
      row.kind,
    ]);
  }

  const unattributedCost = finiteNonNegative(series.breakdowns?.unattributed_operating_cost_usd);
  if (unattributedCost > 0) {
    pushRow([
      'summary',
      'unattributed_operating_cost_usd',
      '未归属异步/失败开销',
      '',
      '',
      '',
      '',
      '',
      '',
      unattributedCost.toFixed(6),
      (-unattributedCost).toFixed(6),
      'background_warmup_or_failed_upstream',
    ]);
  }

  return `\uFEFF${rows.join('\n')}`;
}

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
  const { pushToast } = useToast();
  const runtime = useRuntime();
  const health = runtime.health ?? propHealth;
  const isOffline = runtime.isOffline;

  const [range, setRange] = useState<SavingsRange>('24h');
  const [chartMode, setChartMode] = useState<SavingsChartMode>('cumulative');
  const [exportingMd, setExportingMd] = useState(false);

  // R2-P2-09: Explicit queryKey identity so charts/KPIs ALWAYS label with dataKey's range,
  // never the newly clicked range while loading or after a failed switch!
  const savingsQuery = useServerQuery<SavingsSeries, readonly ['savings', SavingsRange]>({
    queryKey: ['savings', range] as const,
    queryFn: (signal) => apiClient.getSavings(range, signal),
    deps: [authRevision],
    pollIntervalMs: 30000,
    paused: isOffline,
  });

  const sessionsQuery = useServerQuery<SessionReport, readonly ['sessions', SavingsRange]>({
    queryKey: ['sessions', range] as const,
    queryFn: (signal) => apiClient.getSessions(range, signal),
    deps: [authRevision],
    pollIntervalMs: 30000,
    paused: isOffline,
    reportOfflineOnNetworkError: false,
  });

  const xrayQuery = useServerQuery<XRayReport, readonly ['xray', SavingsRange]>({
    queryKey: ['xray', range] as const,
    queryFn: (signal) => apiClient.getXRay(range, signal),
    deps: [authRevision],
    pollIntervalMs: 30000,
    paused: isOffline,
    reportOfflineOnNetworkError: false,
  });

  const series = savingsQuery.data;
  const totals = series?.totals;
  const coverage = series?.coverage ?? null;
  const roi = health?.session_roi ?? health?.roi;
  const consumerUsdPer1M = clampNonNegative(health?.profile?.consumer_input_usd_per_1m);

  const displayedRange: SavingsRange = savingsQuery.dataKey?.[1] ?? range;
  const displayedRangeLabel = RANGE_LABEL[displayedRange];
  const requestedRangeLabel = RANGE_LABEL[range];
  const isPreviousData = savingsQuery.isPreviousData;
  const sessionsDisplayedRange: SavingsRange = sessionsQuery.dataKey?.[1] ?? range;
  const sessionsDisplayedRangeLabel = RANGE_LABEL[sessionsDisplayedRange];
  const xrayDisplayedRange: SavingsRange = xrayQuery.dataKey?.[1] ?? range;
  const xrayDisplayedRangeLabel = RANGE_LABEL[xrayDisplayedRange];

  // Strictly separate the 4 independent metrics (P1-01) — never sum compile_saved into proxy_actual!
  const proxyActual = useMemo<ProxyActualMetrics>(() => {
    if (series?.proxy_actual) return series.proxy_actual;
    const proxySaved = clampNonNegative(totals?.proxy_saved);
    const totalOrig = clampNonNegative(totals?.proxy_orig ?? totals?.orig_tokens);
    const adoptedOrig = clampNonNegative(totals?.proxy_adopted_orig ?? totalOrig);
    const totalSent = Math.max(0, totalOrig - proxySaved);
    const fullRate = totalOrig > 0 ? (proxySaved / totalOrig) * 100 : 0;
    const hitRate = Number.isFinite(totals?.hit_only_ratio_pct)
      ? (totals!.hit_only_ratio_pct as number)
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
      metering_quality: roi?.metering_quality,
      pricing_snapshot_applied: Boolean(roi?.pricing_snapshot_basis === 'request_time_ledger'),
      pricing_configured: pricingConfigured,
      consumer_pricing_configured: roi?.consumer_pricing_configured,
      compiler_pricing_configured: roi?.compiler_pricing_configured,
      operating_cost_complete: roi?.operating_cost_complete,
      unknown_operating_cost_calls: roi?.unknown_operating_cost_calls,
      currency: 'USD',
    };
  }, [consumerUsdPer1M, proxyActual.saved_tokens, proxyActual.total_orig_tokens, roi, series?.net_savings]);

  // R4-P2-13 / R5-P2-06 / R6-P2-02: Render the flow bar on ONE consistent counterfactual basis
  // (local original vs local estimated-after / saved tokens) so aggregate total_sent_tokens never
  // collapses positive estimated savings to a 0% green bar, while deriving total_sent_tokens'
  // provenance label strictly from sent-dimension counts rather than whole-request precision.
  const estimatedOrigTokens = clampNonNegative(proxyActual.total_orig_tokens);
  const estimatedSavedTokens = Math.min(estimatedOrigTokens, clampNonNegative(proxyActual.saved_tokens));
  const estimatedAfterTokens = Math.max(0, estimatedOrigTokens - estimatedSavedTokens);
  const savedWidthPct =
    estimatedOrigTokens > 0
      ? Math.max(0, Math.min(100, (estimatedSavedTokens / estimatedOrigTokens) * 100))
      : 0;
  const remainingWidthPct = estimatedOrigTokens > 0 ? Math.max(0, 100 - savedWidthPct) : 0;
  const totalSentTokens = clampNonNegative(proxyActual.total_sent_tokens);
  const hasSeparateSentSummary =
    estimatedOrigTokens > 0 && totalSentTokens !== estimatedAfterTokens;
  const byMetering = series?.breakdowns?.by_metering;
  const sentMeteringSource = String(netSavings.metering_quality?.sent || '').toLowerCase();
  const hasSentDimensionCounts =
    Number.isFinite(byMetering?.sent_provider_requests) ||
    Number.isFinite(byMetering?.sent_estimated_requests);
  const sentProviderRequests = finiteNonNegative(byMetering?.sent_provider_requests);
  const sentEstimatedRequests = finiteNonNegative(byMetering?.sent_estimated_requests);
  const sentTokensSourceKind: 'provider' | 'mixed' | 'estimated' = hasSentDimensionCounts
    ? sentProviderRequests > 0 && sentEstimatedRequests === 0
      ? 'provider'
      : sentProviderRequests > 0 && sentEstimatedRequests > 0
        ? 'mixed'
        : 'estimated'
    : sentMeteringSource === 'provider'
      ? (byMetering?.estimated_requests ?? 0) === 0
        ? 'provider'
        : 'mixed'
      : sentMeteringSource === 'mixed' ||
          (byMetering?.exact_requests ?? 0) > 0 ||
          String(netSavings.metering_precision || '').toLowerCase() === 'mixed'
        ? 'mixed'
        : 'estimated';
  const isPureProviderSent = sentTokensSourceKind === 'provider';
  const isMixedSentSources = sentTokensSourceKind === 'mixed';

  // R4-P2-04: Surface dropped detail counts across requests, model calls, and workbench records.
  const reqDetailDropped = finiteNonNegative(coverage?.request_detail_dropped ?? coverage?.dropped_entries);
  const modelCallDetailDropped = finiteNonNegative(coverage?.model_call_detail_dropped);
  const workbenchDetailDropped = finiteNonNegative(coverage?.workbench_detail_dropped);
  const totalDetailDropped = reqDetailDropped + modelCallDetailDropped + workbenchDetailDropped;
  const droppedDetailParts: string[] = [];
  if (reqDetailDropped > 0) {
    droppedDetailParts.push(`请求明细 ${reqDetailDropped.toLocaleString()} 条`);
  }
  if (modelCallDetailDropped > 0) {
    droppedDetailParts.push(`模型调用明细 ${modelCallDetailDropped.toLocaleString()} 条`);
  }
  if (workbenchDetailDropped > 0) {
    droppedDetailParts.push(`编译台明细 ${workbenchDetailDropped.toLocaleString()} 条`);
  }

  const handleExportLedger = (format: 'csv' | 'json') => {
    if (!series) return;
    const stamp = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
    const input: InsightsLedgerExportInput = {
      range: displayedRange,
      series,
      netSavings,
      proxyActual,
      compilerWorkbench,
      dryRunPotential,
      coverage,
      liveBreakdown: health?.breakdown,
    };
    if (format === 'csv') {
      triggerBlobDownload(
        `babel-cost-ledger-${displayedRange}-${stamp}.csv`,
        buildInsightsLedgerCSV(input),
        'text/csv;charset=utf-8',
      );
      pushToast({ title: `已导出成本账本 CSV (${displayedRangeLabel})`, tone: 'ok' });
    } else {
      triggerBlobDownload(
        `babel-cost-ledger-${displayedRange}-${stamp}.json`,
        buildInsightsLedgerJSON(input),
        'application/json;charset=utf-8',
      );
      pushToast({ title: `已导出成本账本 JSON (${displayedRangeLabel})`, tone: 'ok' });
    }
  };

  const handleExportMarkdown = async () => {
    if (exportingMd || isOffline) return;
    const targetRange = range;
    setExportingMd(true);
    try {
      const markdown = await apiClient.getReportMarkdown(targetRange);
      const filename = `babel-savings-report-${targetRange}.md`;
      triggerBlobDownload(filename, markdown, 'text/markdown;charset=utf-8');
      pushToast({
        title: `已导出脱敏周报 MD (${RANGE_LABEL[targetRange]})`,
        description: filename,
        tone: 'ok',
      });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '导出脱敏周报失败';
      pushToast({
        title: '导出脱敏周报失败',
        description: msg,
        tone: 'error',
      });
    } finally {
      setExportingMd(false);
    }
  };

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
        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 sm:shrink-0">
          {savingsQuery.stale && <StatusTag tone="warn" label="数据已过期" />}
          <StatusTag
            tone="neutral"
            label={`计量编码 ${health?.profile?.token_encoding || 'estimate'}`}
          />
          <Button
            size="sm"
            variant="secondary"
            disabled={!series}
            onClick={() => handleExportLedger('json')}
          >
            <Download className="h-3 w-3" aria-hidden="true" />
            <span>导出账本 JSON</span>
          </Button>
          <Button
            size="sm"
            variant="secondary"
            disabled={!series}
            onClick={() => handleExportLedger('csv')}
          >
            <Download className="h-3 w-3" aria-hidden="true" />
            <span>导出账本 CSV</span>
          </Button>
          <Button
            size="sm"
            variant="secondary"
            loading={exportingMd}
            disabled={isOffline || exportingMd}
            onClick={() => void handleExportMarkdown()}
          >
            <FileText className="h-3 w-3" aria-hidden="true" />
            <span>{exportingMd ? '导出中…' : '导出脱敏周报 MD'}</span>
          </Button>
          <Button
            size="sm"
            variant="secondary"
            disabled={isOffline}
            onClick={() => {
              void savingsQuery.refetch({ silent: false });
              void sessionsQuery.refetch({ silent: false });
              void xrayQuery.refetch({ silent: false });
            }}
          >
            <RefreshCw className="h-3 w-3" aria-hidden="true" />
            <span>刷新</span>
          </Button>
        </div>
      </div>

      {/* Range & Chart Controls */}
      <div className="babel-hairline-panel flex flex-wrap items-center justify-between gap-3 px-4 py-2">
        <div className="flex flex-wrap items-center gap-3">
          <Tabs
            items={RANGE_TABS}
            activeId={range}
            onChange={setRange}
            ariaLabel="统计时间窗口"
            layoutId="insights-range-tab"
            className="border-b-0"
          />
          {isPreviousData && savingsQuery.refreshing && (
            <span
              data-testid="insights-range-switching"
              className="inline-flex items-center gap-1.5 text-xs text-[var(--accent-cyan)]"
            >
              <Loader2 className="h-3 w-3 animate-spin" aria-hidden="true" />
              <span>
                正在切换至 {requestedRangeLabel}…（当前仍显示 {displayedRangeLabel}）
              </span>
            </span>
          )}
          {isPreviousData && !savingsQuery.refreshing && savingsQuery.error && (
            <span
              data-testid="insights-range-fallback"
              className="inline-flex items-center gap-1.5 text-xs text-[var(--status-warn)]"
            >
              <AlertTriangle className="h-3 w-3 shrink-0" aria-hidden="true" />
              <span>切换失败，仍显示 {displayedRangeLabel}</span>
            </span>
          )}
        </div>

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
          <span>
            {savingsQuery.isAuthError ? `管理接口需要鉴权：${savingsQuery.error}` : savingsQuery.error}
            {isPreviousData ? `（下方仍显示 ${displayedRangeLabel} 的已加载数据）` : ''}
          </span>
          <Button size="sm" variant="secondary" onClick={() => void savingsQuery.refetch({ silent: false })}>
            重试
          </Button>
        </div>
      )}

      {/* R2-P1-04 & R2-P2-01: Data Coverage & Legacy v1 Notice */}
      {coverage && (
        <div
          data-testid="insights-coverage-bar"
          className="space-y-1.5 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5 text-xs"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2 font-mono tabular-nums">
              <Info className="h-3.5 w-3.5 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
              <span className="text-[var(--text-primary)]">
                {coverage.total_proxy_requests === 0 ? (
                  '已计量请求 0 / 0 · 覆盖率 —（暂无代理流量）'
                ) : (
                  <>
                    已计量请求 {coverage.metered_requests.toLocaleString()} /{' '}
                    {coverage.total_proxy_requests.toLocaleString()} · 覆盖率{' '}
                    {coverage.metering_coverage_pct.toFixed(1)}%
                  </>
                )}
              </span>
              {coverage.unmetered_requests > 0 && (
                <StatusTag
                  tone="warn"
                  label={`未计量旁路/超限 ${coverage.unmetered_requests.toLocaleString()} 条`}
                />
              )}
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              {(!coverage.complete || totalDetailDropped > 0) && (
                <StatusTag
                  tone="warn"
                  label={
                    totalDetailDropped > 0
                      ? `部分明细已裁剪 (${totalDetailDropped.toLocaleString()} 条)`
                      : '窗口明细不完整'
                  }
                />
              )}
              {coverage.contains_legacy_v1_data && (
                <StatusTag tone="warn" label="含旧版 v1 历史数据" />
              )}
            </div>
          </div>
          {coverage.contains_legacy_v1_data && (
            <div className="text-[var(--status-warn)]">
              包含旧版 (v1) 统计数据，部分历史零节省透传分母不可恢复；升级后的新请求已完整计入分母。
            </div>
          )}
          {totalDetailDropped > 0 && (
            <div data-testid="insights-coverage-dropped-caption" className="text-[var(--text-muted)]">
              因单条明细容量上限已裁剪早期 {droppedDetailParts.join('、')}
              {coverage.aggregate_complete === false
                ? '；窗口聚合汇总可能不完整。'
                : '；窗口聚合总计仍完整（由持久化桶汇总对齐）。'}
            </div>
          )}
          {totalDetailDropped === 0 && coverage.aggregate_complete === false && (
            <div data-testid="insights-coverage-dropped-caption" className="text-[var(--text-muted)]">
              窗口聚合汇总数据不完整。
            </div>
          )}
        </div>
      )}

      {/* 4 Strictly Separated Honest Metrics (P1-01) — ALWAYS labeled with displayedRange! */}
      <HonestMetricsGrid
        rangeLabel={displayedRangeLabel}
        range={displayedRange}
        proxyActual={proxyActual}
        compilerWorkbench={compilerWorkbench}
        dryRunPotential={dryRunPotential}
        netSavings={netSavings}
        coverage={coverage}
        stale={savingsQuery.stale || isPreviousData}
      />

      {/* Full-Traffic Proxy Token Flow Bar (R4-P2-13: single consistent counterfactual basis) */}
      <div data-testid="insights-token-flow-bar" className="babel-hairline-panel space-y-2 px-4 py-3">
        <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
          <span className="text-[var(--text-primary)]">
            {estimatedOrigTokens > 0
              ? `${displayedRangeLabel}已计量代理流量（估算口径对比）：原始估算 ${formatExactTokens(estimatedOrigTokens)} tokens → 压缩后估算 ${formatExactTokens(estimatedAfterTokens)} tokens，实际代理节省 ${formatExactTokens(proxyActual.saved_tokens)}（全量节省率 ${proxyActual.full_traffic_savings_rate_pct.toFixed(1)}% · 命中均压 ${proxyActual.hit_only_compression_rate_pct.toFixed(1)}%）`
              : `${displayedRangeLabel}尚无代理流量记录`}
          </span>
          {dryRunPotential.potential_saved_tokens > 0 && (
            <span className="font-mono text-xs text-[var(--status-warn)] tabular-nums">
              另有 Dry-Run 测算潜在可省 {formatExactTokens(dryRunPotential.potential_saved_tokens)} tokens
            </span>
          )}
        </div>
        <div className="flex h-2.5 w-full overflow-hidden rounded-[2px] border border-[var(--border-hairline)] bg-[var(--bg-inset)]">
          <div
            data-testid="insights-flow-remaining-bar"
            className="h-full bg-[var(--accent-primary)] transition-[width] duration-300"
            style={{ width: `${Number(remainingWidthPct.toFixed(2))}%` }}
            title={`压缩后估算 ${formatExactTokens(estimatedAfterTokens)} tokens`}
          />
          <div
            data-testid="insights-flow-saved-bar"
            className="h-full bg-[var(--status-ok)] transition-[width] duration-300"
            style={{ width: `${Number(savedWidthPct.toFixed(2))}%` }}
            title={`估算口径节省 ${formatExactTokens(proxyActual.saved_tokens)} tokens (${savedWidthPct.toFixed(1)}%)`}
          />
        </div>
        {hasSeparateSentSummary && (
          <div
            data-testid="insights-provider-sent-tokens"
            data-sent-source={sentTokensSourceKind}
            className="font-mono text-xs text-[var(--text-muted)] tabular-nums"
          >
            {isPureProviderSent
              ? `上游实报发送：${formatExactTokens(totalSentTokens)} tokens（上游实报计费口径，与本地估算口径独立展示）`
              : isMixedSentSources
                ? `实发 Token（含本地估算）：${formatExactTokens(totalSentTokens)} tokens（窗口内混合计量来源汇总，与上方纯估算口径独立展示）`
                : `实发 Token（本地估算）：${formatExactTokens(totalSentTokens)} tokens（窗口内本地计量汇总，与上方反事实估算口径独立展示）`}
          </div>
        )}
        {series?.note && <p className="m-0 text-xs text-[var(--text-muted)]">{series.note}</p>}
      </div>

      {/* Cost Waterfall Ledger (Audit Section 8.3 + R2-P1-01/02) */}
      <CostWaterfallLedger
        rangeLabel={displayedRangeLabel}
        ledger={netSavings}
        sessionRoi={roi}
        onOpenSettings={onNavigate ? () => onNavigate('settings') : undefined}
      />

      {/* Trend Chart */}
      <div
        id={`panel-${range}`}
        role="tabpanel"
        aria-labelledby={`tab-${range}`}
        data-displayed-range={displayedRange}
        className="babel-hairline-panel p-4"
      >
        {savingsQuery.loading && !series ? (
          <Skeleton lines={6} />
        ) : (
          <SavingsChart
            series={
              series ?? {
                range: displayedRange,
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
            range={displayedRange}
            consumerUsdPer1M={consumerUsdPer1M}
          />
        )}
      </div>

      {/* Agent Session Timeline & Context Watermark Panel (Milestone 2D v4.2.0 — synchronized with active range) */}
      <SessionTimelinePanel
        report={sessionsQuery.data}
        rangeLabel={sessionsDisplayedRangeLabel}
        loading={sessionsQuery.loading}
        refreshing={sessionsQuery.refreshing}
        error={sessionsQuery.error}
        isPreviousData={sessionsQuery.isPreviousData}
        requestedRangeLabel={requestedRangeLabel}
        onRetry={() => void sessionsQuery.refetch({ silent: false })}
      />

      {/* Context Bloat X-Ray Panel (Milestone 2 v3.0.0 — synchronized with active range) */}
      <ContextXRayPanel
        report={xrayQuery.data}
        rangeLabel={xrayDisplayedRangeLabel}
        loading={xrayQuery.loading}
        refreshing={xrayQuery.refreshing}
        error={xrayQuery.error}
        isPreviousData={xrayQuery.isPreviousData}
        requestedRangeLabel={requestedRangeLabel}
        onRetry={() => void xrayQuery.refetch({ silent: false })}
      />

      {/* Why Not Compressed Distribution (Audit Section 8.2) */}
      <WhyNotCompressedPanel items={series?.why_not_compressed} />

      {/* Multi-Dimensional Breakdown Panel (Audit Section 8.3 & A-P2-01 Reconciliation) */}
      <SavingsBreakdownPanel
        breakdowns={series?.breakdowns}
        liveBreakdown={health?.breakdown}
        consumerUsdPer1M={consumerUsdPer1M}
        totalNetSavedUsd={series?.net_savings?.net_saved_usd}
        operatingCostComplete={netSavings.operating_cost_complete}
        unknownOperatingCostCalls={netSavings.unknown_operating_cost_calls}
        onNavigate={onNavigate}
      />
    </section>
  );
}
