import { useCallback, useEffect, useRef, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { apiClient, BabelApiError } from '../api/client';
import type { SavingsRange, SavingsSeries } from '../api/types';
import BreakdownTables from '../components/insights/BreakdownTables';
import SavingsChart, { type SavingsChartMode } from '../components/insights/SavingsChart';
import {
  clampNonNegative,
  formatCompactTokens,
  formatExactTokens,
  formatSignedUsd,
} from '../components/insights/chartUtils';
import CountUp from '../components/react-bits/CountUp';
import DecryptedText from '../components/react-bits/DecryptedText';
import SpotlightCard from '../components/react-bits/SpotlightCard';
import Button from '../components/ui/Button';
import Skeleton from '../components/ui/Skeleton';
import StatusTag from '../components/ui/StatusTag';
import Tabs, { type TabItem } from '../components/ui/Tabs';
import type { ViewProps } from './ProxyView';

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

export default function InsightsView({ health, authRevision, onNavigate }: ViewProps) {
  const [range, setRange] = useState<SavingsRange>('24h');
  const [chartMode, setChartMode] = useState<SavingsChartMode>('cumulative');
  const [series, setSeries] = useState<SavingsSeries | null>(null);
  const [loading, setLoading] = useState(true);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);
  const [isAuthError, setIsAuthError] = useState(false);

  const reqSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  const fetchSeries = useCallback(
    async (silent = false) => {
      abortRef.current?.abort();
      const controller = new AbortController();
      abortRef.current = controller;
      const seq = ++reqSeqRef.current;
      if (!silent) setLoading(true);

      try {
        const data = await apiClient.getSavings(range, controller.signal);
        if (seq !== reqSeqRef.current || controller.signal.aborted) return;
        setSeries(data);
        setErrorMsg(null);
        setIsAuthError(false);
      } catch (err) {
        if (controller.signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) {
          return;
        }
        if (seq !== reqSeqRef.current) return;
        const apiErr = err instanceof BabelApiError ? err : null;
        setIsAuthError(Boolean(apiErr?.authRequired));
        setErrorMsg(err instanceof Error ? err.message : '加载节省趋势失败');
      } finally {
        if (seq === reqSeqRef.current && !controller.signal.aborted) {
          setLoading(false);
        }
      }
    },
    [range],
  );

  useEffect(() => {
    void fetchSeries(false);
    return () => {
      abortRef.current?.abort();
    };
  }, [fetchSeries, authRevision]);

  useEffect(() => {
    const timer = window.setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      void fetchSeries(true);
    }, 30000);
    return () => window.clearInterval(timer);
  }, [fetchSeries]);

  const totals = series?.totals;
  const origTokens = clampNonNegative(totals?.orig_tokens);
  const savedTokens = clampNonNegative(totals?.saved_tokens);
  const sentTokens = Math.max(0, origTokens - savedTokens);
  const ratioPct = origTokens > 0 ? clampNonNegative(totals?.ratio_pct) || (savedTokens / origTokens) * 100 : 0;
  const eventsCount = clampNonNegative(totals?.events);
  const drySaved = clampNonNegative(totals?.dry_run_saved);
  const dryOrig = clampNonNegative(totals?.dry_run_orig);
  const sentWidthPct = origTokens > 0 ? Math.max(0, Math.min(100, (sentTokens / origTokens) * 100)) : 0;
  const savedWidthPct = origTokens > 0 ? Math.max(0, 100 - sentWidthPct) : 0;
  const roi = health?.roi;
  const consumerUsdPer1M = clampNonNegative(health?.profile?.consumer_input_usd_per_1m);
  const windowEstimatedUsd = consumerUsdPer1M > 0 ? (savedTokens * consumerUsdPer1M) / 1e6 : 0;
  const pricingConfigured = Boolean(roi?.pricing_configured || consumerUsdPer1M > 0);

  return (
    <section className="space-y-4">
      {/* Header */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">
            <DecryptedText text="节省看板" animateOn="view" />
          </h1>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            1h / 24h / 7d 跨通道 Token 节省趋势、协议与角色分布及 ROI 分析
          </p>
        </div>
        <div className="flex items-center gap-2">
          <StatusTag
            tone="neutral"
            label={`计量编码 ${health?.profile?.token_encoding || 'estimate'}`}
          />
          <Button size="sm" variant="secondary" onClick={() => void fetchSeries(false)}>
            <RefreshCw className="h-3 w-3" aria-hidden="true" />
            <span>刷新</span>
          </Button>
        </div>
      </div>

      {/* Controls */}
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

      {errorMsg && (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--status-error)] bg-[var(--status-error-tint)] px-3 py-2 text-xs text-[var(--status-error)]"
        >
          <span>{isAuthError ? `管理接口需要鉴权：${errorMsg}` : errorMsg}</span>
          <Button size="sm" variant="secondary" onClick={() => void fetchSeries(false)}>
            重试
          </Button>
        </div>
      )}

      {/* Hero KPI Strip */}
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-5">
        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">实际节省 Token</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--status-ok)] tabular-nums">
            <CountUp to={savedTokens} separator="," />
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            代理 {formatCompactTokens(clampNonNegative(totals?.proxy_saved))} · 编译台{' '}
            {formatCompactTokens(clampNonNegative(totals?.compile_saved))}
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">原始总 Token</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--text-primary)] tabular-nums">
            <CountUp to={origTokens} separator="," />
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            实际发送 {formatCompactTokens(sentTokens)}
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">综合节省率</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--accent-cyan)] tabular-nums">
            <CountUp to={Number(ratioPct.toFixed(1))} decimals={1} suffix="%" />
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            {RANGE_LABEL[range]}口径
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">有效事件数</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--text-primary)] tabular-nums">
            <CountUp to={eventsCount} separator="," />
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            步长 {series?.step_seconds ? `${series.step_seconds}s` : '—'}
          </div>
        </SpotlightCard>

        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">Dry-Run 潜在可省</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--status-warn)] tabular-nums">
            <CountUp to={drySaved} separator="," />
          </div>
          <div className="mt-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            {dryOrig > 0 ? `潜在率 ${((drySaved / dryOrig) * 100).toFixed(1)}%` : '仅测算未改写'}
          </div>
        </SpotlightCard>
      </div>

      {/* Token Flow Bar */}
      <div className="babel-hairline-panel space-y-2 px-4 py-3">
        <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
          <span className="text-[var(--text-primary)]">
            {origTokens > 0
              ? `${RANGE_LABEL[range]}：原本需发送 ${formatExactTokens(origTokens)} tokens，实际发送 ${formatExactTokens(sentTokens)}，累计节省 ${formatExactTokens(savedTokens)}（${ratioPct.toFixed(1)}%）`
              : `${RANGE_LABEL[range]}尚无实际节省流量记录`}
          </span>
          {drySaved > 0 && (
            <span className="font-mono text-xs text-[var(--status-warn)] tabular-nums">
              另有 Dry-Run 测算潜在可省 {formatExactTokens(drySaved)} tokens
            </span>
          )}
        </div>
        <div className="flex h-2.5 w-full overflow-hidden rounded-[2px] border border-[var(--border-hairline)] bg-[var(--bg-inset)]">
          <div
            className="h-full bg-[var(--accent-primary)] transition-[width] duration-300"
            style={{ width: `${sentWidthPct.toFixed(2)}%` }}
            title={`实际发送 ${formatExactTokens(sentTokens)}`}
          />
          <div
            className="h-full bg-[var(--status-ok)] transition-[width] duration-300"
            style={{ width: `${savedWidthPct.toFixed(2)}%` }}
            title={`节省 ${formatExactTokens(savedTokens)}`}
          />
        </div>
        {series?.note && (
          <p className="m-0 text-xs text-[var(--text-muted)]">{series.note}</p>
        )}
      </div>

      {/* 2025-26 USD ROI Strip */}
      <div
        data-testid="insights-usd-roi"
        className="babel-hairline-panel overflow-hidden"
      >
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2">
          <span className="font-mono text-xs font-semibold text-[var(--text-primary)]">
            2025-26 美元成本节省与 ROI（{RANGE_LABEL[range]} + 会话累计）
          </span>
          <div className="flex items-center gap-2">
            <span className="font-mono text-xs text-[var(--text-muted)]">
              {roi?.pricing_disclaimer || '估算费用基于方案单价配置（2025-26 主流模型费率可在设置页自定义）'}
            </span>
            {!pricingConfigured && onNavigate && (
              <Button size="sm" variant="ghost" onClick={() => onNavigate('settings')}>
                配置单价
              </Button>
            )}
          </div>
        </div>
        <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] sm:grid-cols-2 lg:grid-cols-4 lg:divide-x lg:divide-y-0">
          <div className="px-4 py-2.5">
            <div className="text-xs text-[var(--text-muted)]">{RANGE_LABEL[range]}窗口毛节省</div>
            <div className="mt-1 font-mono text-lg font-semibold text-[var(--status-ok)] tabular-nums">
              {consumerUsdPer1M > 0 ? formatSignedUsd(windowEstimatedUsd) : '$0.0000'}
            </div>
            <div className="mt-0.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
              {consumerUsdPer1M > 0
                ? `消费侧单价 $${consumerUsdPer1M}/1M tok`
                : '未配置消费侧单价'}
            </div>
          </div>

          <div className="px-4 py-2.5">
            <div className="text-xs text-[var(--text-muted)]">会话净节省 (扣编译成本)</div>
            <div
              className={`mt-1 font-mono text-lg font-semibold tabular-nums ${
                (roi?.net_saved_usd ?? 0) < 0 ? 'text-[var(--status-error)]' : 'text-[var(--status-ok)]'
              }`}
            >
              {pricingConfigured ? formatSignedUsd(roi?.net_saved_usd ?? 0) : '$0.0000'}
            </div>
            <div className="mt-0.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
              毛省 {formatSignedUsd(roi?.consumer_gross_saved_usd ?? 0)} · 编译费{' '}
              {formatSignedUsd(roi?.compiler_cost_usd ?? 0)}
            </div>
          </div>

          <div className="px-4 py-2.5">
            <div className="text-xs text-[var(--text-muted)]">含上游缓存综合节省</div>
            <div className="mt-1 font-mono text-lg font-semibold text-[var(--accent-cyan)] tabular-nums">
              {pricingConfigured ? formatSignedUsd(roi?.combined_saved_usd ?? 0) : '$0.0000'}
            </div>
            <div className="mt-0.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
              上游缓存命中省 {formatSignedUsd(roi?.upstream_cache_saved_usd ?? 0)}
            </div>
          </div>

          <div className="px-4 py-2.5">
            <div className="text-xs text-[var(--text-muted)]">ROI 倍数 / 盈亏平衡</div>
            <div className="mt-1 font-mono text-lg font-semibold text-[var(--text-primary)] tabular-nums">
              {typeof roi?.roi_multiple === 'number' ? `${roi.roi_multiple.toFixed(2)}x` : '—'}
            </div>
            <div className="mt-0.5 font-mono text-xs text-[var(--text-muted)] tabular-nums">
              {roi?.cost_break_even_reached
                ? '已达成本盈亏平衡'
                : roi?.break_even_reached
                  ? 'Token 已净正收益'
                  : '等待更多样本'}
            </div>
          </div>
        </div>
      </div>

      {/* Main SVG Chart */}
      <div
        id={`panel-${range}`}
        role="tabpanel"
        aria-labelledby={`tab-${range}`}
        className="babel-hairline-panel p-4"
      >
        {loading && !series ? (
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

      {/* Protocol & Role Breakdown Tables */}
      <BreakdownTables breakdown={health?.breakdown} consumerUsdPer1M={consumerUsdPer1M} />
    </section>
  );
}
