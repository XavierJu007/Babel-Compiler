import { useEffect, useMemo, useRef, useState } from 'react';
import { Pin, X } from 'lucide-react';
import type { SavingsRange, SavingsSeries } from '../../api/types';
import Button from '../ui/Button';
import EmptyState from '../ui/EmptyState';
import {
  clampNonNegative,
  clampTooltipLeft,
  computeBucketSavingsRatioPct,
  computeDryRunRatioPct,
  computeEndLabelPositions,
  describeBucketTooltip,
  formatBucketTime,
  formatCompactTokens,
  formatExactTokens,
  formatSignedUsd,
  niceAxisCeiling,
} from './chartUtils';

export type SavingsChartMode = 'cumulative' | 'detail' | 'ratio';

export interface SavingsChartProps {
  series: SavingsSeries;
  mode: SavingsChartMode;
  range: SavingsRange;
  consumerUsdPer1M?: number;
}

const SVG_W = 960;
const SVG_H = 320;
const PAD = { left: 64, right: 24, top: 24, bottom: 40 };
const PLOT_W = SVG_W - PAD.left - PAD.right;
const PLOT_H = SVG_H - PAD.top - PAD.bottom;
const BASE_BOTTOM = PAD.top + PLOT_H;
const TOOLTIP_MIN_WIDTH = 296;
const TOOLTIP_MAX_WIDTH = 380;

export default function SavingsChart({
  series,
  mode,
  range,
  consumerUsdPer1M = 0,
}: SavingsChartProps) {
  const containerRef = useRef<HTMLDivElement>(null);
  const [containerWidth, setContainerWidth] = useState<number>(SVG_W);
  const [hoverIndex, setHoverIndex] = useState<number | null>(null);
  const [pinnedIndex, setPinnedIndex] = useState<number | null>(null);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const measure = () => {
      if (el.clientWidth > 0) {
        setContainerWidth(el.clientWidth);
      }
    };
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    setHoverIndex(null);
    setPinnedIndex(null);
  }, [series, mode, range]);

  const points = useMemo(() => (Array.isArray(series?.points) ? series.points : []), [series?.points]);

  const computed = useMemo(() => {
    const cum: number[] = [];
    const dcum: number[] = [];
    const ratios: number[] = [];
    const dryRatios: number[] = [];
    let runReal = 0;
    let runDry = 0;
    let maxBucket = 0;
    let nonZeroCount = 0;
    let hasCompile = false;
    let hasDryRun = false;
    let hasAnyData = false;

    for (const pt of points) {
      const pSaved = clampNonNegative(pt.proxy_saved);
      const pOrig = clampNonNegative(pt.proxy_total_orig ?? pt.proxy_orig);
      const cSaved = clampNonNegative(pt.compile_saved);
      const drSaved = clampNonNegative(pt.dry_run_saved);
      if (cSaved > 0) hasCompile = true;
      if (drSaved > 0) hasDryRun = true;
      if (pSaved > 0 || pOrig > 0 || cSaved > 0 || drSaved > 0) {
        nonZeroCount += 1;
        hasAnyData = true;
      }
      if (pSaved > maxBucket) maxBucket = pSaved;
      if (cSaved > maxBucket) maxBucket = cSaved;
      if (drSaved > maxBucket) maxBucket = drSaved;
      runReal += pSaved;
      runDry += drSaved;
      cum.push(runReal);
      dcum.push(runDry);
      ratios.push(computeBucketSavingsRatioPct(pt));
      dryRatios.push(computeDryRunRatioPct(pt));
    }

    const rawMax =
      mode === 'cumulative'
        ? Math.max(cum[cum.length - 1] || 0, dcum[dcum.length - 1] || 0)
        : mode === 'ratio'
          ? 100
          : maxBucket;
    const yMax = mode === 'ratio' ? 100 : niceAxisCeiling(rawMax);
    return { cum, dcum, ratios, dryRatios, hasCompile, hasDryRun, hasAnyData, nonZeroCount, yMax };
  }, [mode, points]);

  if (points.length === 0 || !computed.hasAnyData) {
    return (
      <EmptyState
        title="该时间段暂无节省记录"
        description="在「提示词编译」页完成一次编译，或让客户端通过透明代理发送请求后，此处将呈现趋势图与分桶明细。"
      />
    );
  }

  const slotW = PLOT_W / points.length;
  const rangeKey = series.range || range;
  const stepSeconds = Number(series.step_seconds) || 60;
  const labelStep = Math.max(1, Math.floor(points.length / 6));
  const yFor = (val: number) => BASE_BOTTOM - (clampNonNegative(val) / computed.yMax) * PLOT_H;

  const buildStepPoints = (arr: number[]) => {
    const pts: string[] = [`${PAD.left.toFixed(1)},${BASE_BOTTOM.toFixed(1)}`];
    for (let i = 0; i < arr.length; i++) {
      const xL = PAD.left + i * slotW;
      const xR = PAD.left + (i + 1) * slotW;
      const y = yFor(arr[i]);
      pts.push(`${xL.toFixed(1)},${y.toFixed(1)}`);
      pts.push(`${xR.toFixed(1)},${y.toFixed(1)}`);
    }
    return pts;
  };

  const buildCenterPoints = (arr: number[]) =>
    arr.map((val, idx) => {
      const cx = PAD.left + (idx + 0.5) * slotW;
      return `${cx.toFixed(1)},${yFor(val).toFixed(1)}`;
    });

  const realPts = mode === 'cumulative' ? buildStepPoints(computed.cum) : [];
  const dryPts = mode === 'cumulative' && computed.hasDryRun ? buildStepPoints(computed.dcum) : [];
  const areaPts =
    mode === 'cumulative'
      ? [
          `${PAD.left.toFixed(1)},${BASE_BOTTOM.toFixed(1)}`,
          ...realPts.slice(1),
          `${(SVG_W - PAD.right).toFixed(1)},${BASE_BOTTOM.toFixed(1)}`,
        ]
      : [];

  const ratioPts = mode === 'ratio' ? buildCenterPoints(computed.ratios) : [];
  const dryRatioPts = mode === 'ratio' && computed.hasDryRun ? buildCenterPoints(computed.dryRatios) : [];
  const ratioAreaPts =
    mode === 'ratio' && ratioPts.length > 0
      ? [
          `${(PAD.left + 0.5 * slotW).toFixed(1)},${BASE_BOTTOM.toFixed(1)}`,
          ...ratioPts,
          `${(PAD.left + (points.length - 0.5) * slotW).toFixed(1)},${BASE_BOTTOM.toFixed(1)}`,
        ]
      : [];

  const finalCum = computed.cum[computed.cum.length - 1] || 0;
  const finalDry = computed.dcum[computed.dcum.length - 1] || 0;
  const endLabels = computeEndLabelPositions(
    yFor(finalCum) - 8,
    yFor(finalDry) - 8,
    PAD.top + 10,
    BASE_BOTTOM - 6,
    20,
  );

  const avgRatioPct = clampNonNegative(
    series.proxy_actual?.full_traffic_savings_rate_pct ?? series.totals?.ratio_pct,
  );
  const lastDryRatio = computed.dryRatios[computed.dryRatios.length - 1] || 0;
  const ratioEndLabels = computeEndLabelPositions(
    yFor(avgRatioPct) - 8,
    yFor(lastDryRatio) - 8,
    PAD.top + 10,
    BASE_BOTTOM - 6,
    20,
  );

  const activeIndex = pinnedIndex ?? hoverIndex;
  const activePoint = activeIndex !== null ? points[activeIndex] : undefined;
  const activeCx = activeIndex !== null ? PAD.left + (activeIndex + 0.5) * slotW : 0;
  const effectiveWidth = containerRef.current?.clientWidth || containerWidth || SVG_W;
  const maxTooltipInContainer = Math.max(220, effectiveWidth - 16);
  const clampWidth = Math.min(TOOLTIP_MAX_WIDTH, Math.max(TOOLTIP_MIN_WIDTH, maxTooltipInContainer));
  const anchorPx = (activeCx / SVG_W) * effectiveWidth;
  const tooltipLeft = clampTooltipLeft(anchorPx, effectiveWidth, Math.min(clampWidth, maxTooltipInContainer), 8);
  const tooltipLines =
    activePoint && activeIndex !== null
      ? describeBucketTooltip(activePoint, computed.cum[activeIndex] || 0, rangeKey, stepSeconds, consumerUsdPer1M)
      : [];

  const pinnedPoint = pinnedIndex !== null ? points[pinnedIndex] : undefined;
  const pinnedProxySaved = pinnedPoint ? clampNonNegative(pinnedPoint.proxy_saved) : 0;
  const pinnedCompileSaved = pinnedPoint ? clampNonNegative(pinnedPoint.compile_saved) : 0;
  const pinnedOrig = pinnedPoint
    ? clampNonNegative(pinnedPoint.proxy_total_orig ?? pinnedPoint.proxy_orig)
    : 0;
  const pinnedSent = Math.max(0, pinnedOrig - pinnedProxySaved);
  const pinnedRatio = pinnedOrig > 0 ? (pinnedProxySaved / pinnedOrig) * 100 : 0;
  const pinnedUsd =
    typeof pinnedPoint?.net_saved_usd === 'number'
      ? pinnedPoint.net_saved_usd
      : consumerUsdPer1M > 0
        ? (pinnedProxySaved * consumerUsdPer1M) / 1e6
        : 0;

  return (
    <div className="space-y-2.5">
      {/* Legend + Interaction hint */}
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--text-muted)]">
        <div className="flex flex-wrap items-center gap-4">
          {mode === 'cumulative' ? (
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-[2px] bg-[var(--accent-primary)]" aria-hidden="true" />
              <span>实际代理节省（累计）</span>
            </span>
          ) : mode === 'ratio' ? (
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-[2px] bg-[var(--accent-cyan)]" aria-hidden="true" />
              <span>代理全量节省率 (%)</span>
            </span>
          ) : (
            <>
              <span className="inline-flex items-center gap-1.5">
                <span className="h-2.5 w-2.5 rounded-[2px] bg-[var(--accent-primary)]" aria-hidden="true" />
                <span>代理实省</span>
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span className="h-2.5 w-2.5 rounded-[2px] bg-[var(--accent-cyan)]" aria-hidden="true" />
                <span>编译台缩减（独立）</span>
              </span>
            </>
          )}
          {computed.hasDryRun && (
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-[2px] bg-[var(--status-warn)]" aria-hidden="true" />
              <span>{mode === 'ratio' ? 'Dry-Run 潜在压缩率 (%)' : 'Dry-Run 潜在（仅测算）'}</span>
            </span>
          )}
        </div>
        <span className="font-mono text-xs text-[var(--text-faint)]">
          点击柱/时间槽可固定检查明细 · Esc 取消
        </span>
      </div>

      {/* Interactive SVG Canvas (borderless inside parent hairline panel to prevent nested-cards) */}
      <div
        ref={containerRef}
        className="relative w-full overflow-hidden bg-[var(--bg-inset)] p-1"
        onMouseLeave={() => setHoverIndex(null)}
      >
        <svg
          viewBox={`0 0 ${SVG_W} ${SVG_H}`}
          role="img"
          aria-label="节省趋势图表"
          className="block h-auto w-full select-none"
        >
          <defs>
            <linearGradient id="babel-savings-fill" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor="var(--accent-primary)" stopOpacity="0.28" />
              <stop offset="100%" stopColor="var(--accent-primary)" stopOpacity="0.02" />
            </linearGradient>
            <linearGradient id="babel-ratio-fill" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor="var(--accent-cyan)" stopOpacity="0.24" />
              <stop offset="100%" stopColor="var(--accent-cyan)" stopOpacity="0.02" />
            </linearGradient>
          </defs>

          {/* 5 Horizontal Grid Lines & Y-Axis Ticks */}
          {[0, 1, 2, 3, 4].map((step) => {
            const frac = step / 4;
            const y = PAD.top + PLOT_H * (1 - frac);
            const tickLabel =
              mode === 'ratio' ? `${Math.round(100 * frac)}%` : formatCompactTokens(computed.yMax * frac);
            return (
              <g key={step}>
                <line
                  x1={PAD.left}
                  y1={y.toFixed(1)}
                  x2={SVG_W - PAD.right}
                  y2={y.toFixed(1)}
                  stroke={step === 0 ? 'var(--border-strong)' : 'var(--border-hairline)'}
                  strokeWidth={1}
                  strokeDasharray={step === 0 ? undefined : '3 3'}
                />
                <text
                  x={PAD.left - 8}
                  y={(y + 4).toFixed(1)}
                  textAnchor="end"
                  fill="var(--text-muted)"
                  fontSize="12"
                  fontFamily="var(--font-mono)"
                >
                  {tickLabel}
                </text>
              </g>
            );
          })}

          {mode === 'cumulative' ? (
            <g>
              <polygon points={areaPts.join(' ')} fill="url(#babel-savings-fill)" />
              <polyline
                points={realPts.join(' ')}
                fill="none"
                stroke="var(--accent-primary)"
                strokeWidth={2}
                strokeLinejoin="round"
              />
              {points.map((pt, idx) => {
                const realSaved = clampNonNegative(pt.proxy_saved);
                if (realSaved <= 0) return null;
                const cx = PAD.left + (idx + 0.5) * slotW;
                return (
                  <circle
                    key={`dot-${idx}`}
                    cx={cx.toFixed(1)}
                    cy={yFor(computed.cum[idx]).toFixed(1)}
                    r={pinnedIndex === idx ? 4.5 : 3}
                    fill={pinnedIndex === idx ? 'var(--status-ok)' : 'var(--accent-cyan)'}
                    stroke="var(--bg-inset)"
                    strokeWidth={1}
                  />
                );
              })}

              <text
                data-testid="cum-end-label-real"
                x={(SVG_W - PAD.right).toFixed(1)}
                y={endLabels.realY.toFixed(1)}
                textAnchor="end"
                fill="var(--text-primary)"
                fontSize="12"
                fontWeight="600"
                fontFamily="var(--font-mono)"
              >
                {`累计 ${formatCompactTokens(finalCum)}`}
              </text>

              {computed.hasDryRun && (
                <>
                  <polyline
                    points={dryPts.join(' ')}
                    fill="none"
                    stroke="var(--status-warn)"
                    strokeWidth={1.75}
                    strokeDasharray="5 3"
                  />
                  <text
                    data-testid="cum-end-label-dry"
                    x={(SVG_W - PAD.right).toFixed(1)}
                    y={endLabels.dryY.toFixed(1)}
                    textAnchor="end"
                    fill="var(--status-warn)"
                    fontSize="12"
                    fontWeight="600"
                    fontFamily="var(--font-mono)"
                  >
                    {`潜在 ${formatCompactTokens(finalDry)}`}
                  </text>
                </>
              )}
            </g>
          ) : mode === 'ratio' ? (
            <g>
              {ratioAreaPts.length > 0 && (
                <polygon points={ratioAreaPts.join(' ')} fill="url(#babel-ratio-fill)" />
              )}
              <polyline
                points={ratioPts.join(' ')}
                fill="none"
                stroke="var(--accent-cyan)"
                strokeWidth={2}
                strokeLinejoin="round"
              />
              {points.map((pt, idx) => {
                const orig = clampNonNegative(pt.proxy_total_orig ?? pt.proxy_orig);
                if (orig <= 0) return null;
                const cx = PAD.left + (idx + 0.5) * slotW;
                return (
                  <circle
                    key={`ratio-dot-${idx}`}
                    cx={cx.toFixed(1)}
                    cy={yFor(computed.ratios[idx]).toFixed(1)}
                    r={pinnedIndex === idx ? 4.5 : 3}
                    fill={pinnedIndex === idx ? 'var(--status-ok)' : 'var(--accent-cyan)'}
                    stroke="var(--bg-inset)"
                    strokeWidth={1}
                  />
                );
              })}
              <text
                data-testid="ratio-end-label-real"
                x={(SVG_W - PAD.right).toFixed(1)}
                y={ratioEndLabels.realY.toFixed(1)}
                textAnchor="end"
                fill="var(--text-primary)"
                fontSize="12"
                fontWeight="600"
                fontFamily="var(--font-mono)"
              >
                {`全量 ${avgRatioPct.toFixed(1)}%`}
              </text>
              {computed.hasDryRun && (
                <>
                  <polyline
                    points={dryRatioPts.join(' ')}
                    fill="none"
                    stroke="var(--status-warn)"
                    strokeWidth={1.75}
                    strokeDasharray="5 3"
                  />
                  <text
                    data-testid="ratio-end-label-dry"
                    x={(SVG_W - PAD.right).toFixed(1)}
                    y={ratioEndLabels.dryY.toFixed(1)}
                    textAnchor="end"
                    fill="var(--status-warn)"
                    fontSize="12"
                    fontWeight="600"
                    fontFamily="var(--font-mono)"
                  >
                    {`潜在 ${lastDryRatio.toFixed(1)}%`}
                  </text>
                </>
              )}
            </g>
          ) : (
            <g>
              {points.map((pt, idx) => {
                const cx = PAD.left + (idx + 0.5) * slotW;
                const pSaved = clampNonNegative(pt.proxy_saved);
                const cSaved = clampNonNegative(pt.compile_saved);
                const drSaved = clampNonNegative(pt.dry_run_saved);

                // Strictly separate side-by-side grouped bars (P1-01):
                // NEVER stack compile_saved on proxy_saved and NEVER sum pSaved + cSaved.
                const activeSeries: Array<{
                  key: 'proxy' | 'compile' | 'dry-run';
                  value: number;
                  fill: string;
                  opacity?: number;
                }> = [
                  { key: 'proxy', value: pSaved, fill: 'var(--accent-primary)' },
                  ...(computed.hasCompile
                    ? [{ key: 'compile' as const, value: cSaved, fill: 'var(--accent-cyan)' }]
                    : []),
                  ...(computed.hasDryRun
                    ? [{ key: 'dry-run' as const, value: drSaved, fill: 'var(--status-warn)', opacity: 0.85 }]
                    : []),
                ];

                const seriesCount = activeSeries.length;
                const groupW = Math.min(slotW * 0.78, seriesCount * 28);
                const gap = seriesCount > 1 ? Math.min(3, groupW * 0.08) : 0;
                const barW = Math.max(2, (groupW - gap * (seriesCount - 1)) / seriesCount);
                const groupStart = cx - groupW / 2;

                return (
                  <g key={`bar-${idx}`}>
                    {activeSeries.map((s, sIdx) => {
                      const rawH = (s.value / computed.yMax) * PLOT_H;
                      const barH = Math.min(PLOT_H, Math.max(0, rawH));
                      if (barH <= 0) return null;
                      const x = groupStart + sIdx * (barW + gap);
                      const y = BASE_BOTTOM - barH;
                      return (
                        <g key={`${s.key}-${idx}`}>
                          <rect
                            data-series={s.key}
                            x={x.toFixed(1)}
                            y={y.toFixed(1)}
                            width={barW.toFixed(1)}
                            height={barH.toFixed(1)}
                            rx={2}
                            fill={s.fill}
                            opacity={s.opacity}
                          />
                          {computed.nonZeroCount <= 12 && s.key === 'proxy' && s.value > 0 && (
                            <text
                              data-series-label="proxy"
                              x={(x + barW / 2).toFixed(1)}
                              y={Math.max(PAD.top + 10, y - 5).toFixed(1)}
                              textAnchor="middle"
                              fill="var(--text-secondary)"
                              fontSize="12"
                              fontFamily="var(--font-mono)"
                            >
                              {formatCompactTokens(s.value)}
                            </text>
                          )}
                        </g>
                      );
                    })}
                  </g>
                );
              })}
            </g>
          )}

          {/* X-Axis Time Ticks */}
          {points.map((pt, idx) => {
            const isEdge = idx === 0 || idx === points.length - 1;
            const onStep = idx % labelStep === 0;
            if (!onStep && !isEdge) return null;
            if (idx === points.length - 1 && idx !== 0 && idx % labelStep < Math.ceil(labelStep / 2)) {
              return null;
            }
            const cx = PAD.left + (idx + 0.5) * slotW;
            return (
              <text
                key={`xlabel-${idx}`}
                x={cx.toFixed(1)}
                y={SVG_H - 12}
                textAnchor="middle"
                fill="var(--text-muted)"
                fontSize="12"
                fontFamily="var(--font-mono)"
              >
                {formatBucketTime(pt.t, rangeKey, false)}
              </text>
            );
          })}

          {/* Hover / Pinned Guide Line */}
          {activeIndex !== null && (
            <line
              x1={activeCx.toFixed(1)}
              y1={PAD.top}
              x2={activeCx.toFixed(1)}
              y2={BASE_BOTTOM}
              stroke={pinnedIndex === activeIndex ? 'var(--status-ok)' : 'var(--accent-cyan)'}
              strokeWidth={pinnedIndex === activeIndex ? 1.5 : 1}
              strokeDasharray={pinnedIndex === activeIndex ? undefined : '3 3'}
            />
          )}

          {/* Accessible Keyboard-Focusable & Click-to-Pin Interactive Hit Slots */}
          {points.map((pt, idx) => {
            const slotX = PAD.left + idx * slotW;
            const timeLabel = formatBucketTime(pt.t, rangeKey, true);
            const isPinned = pinnedIndex === idx;
            return (
              <rect
                key={`hit-${idx}`}
                x={slotX.toFixed(1)}
                y={PAD.top}
                width={slotW.toFixed(1)}
                height={PLOT_H}
                fill="transparent"
                tabIndex={0}
                role="button"
                aria-pressed={isPinned}
                aria-label={`时间桶 ${timeLabel}，累计节省 ${formatCompactTokens(computed.cum[idx] || 0)}，压缩率 ${computed.ratios[idx].toFixed(1)}%`}
                onMouseEnter={() => setHoverIndex(idx)}
                onFocus={() => setHoverIndex(idx)}
                onClick={() => setPinnedIndex((prev) => (prev === idx ? null : idx))}
                onKeyDown={(e) => {
                  if (e.key === 'Escape') {
                    setPinnedIndex(null);
                    setHoverIndex(null);
                  } else if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    setPinnedIndex((prev) => (prev === idx ? null : idx));
                  }
                }}
                className="cursor-crosshair focus:outline-none"
              />
            );
          })}
        </svg>

        {/* Widened, Non-Wrapping Clamped HTML Tooltip */}
        {activeIndex !== null && tooltipLines.length > 0 && (
          <div
            role="status"
            data-testid="savings-chart-tooltip"
            style={{
              left: `${tooltipLeft}px`,
              minWidth: effectiveWidth >= TOOLTIP_MIN_WIDTH + 16 ? `${TOOLTIP_MIN_WIDTH}px` : undefined,
              maxWidth: `${Math.min(TOOLTIP_MAX_WIDTH, maxTooltipInContainer)}px`,
              top: '12px',
              boxShadow: 'var(--shadow-popover)',
            }}
            className="pointer-events-none absolute z-10 w-max min-w-[296px] max-w-[380px] whitespace-nowrap rounded-[4px] border border-[var(--border-strong)] bg-[var(--bg-surface)] px-3 py-2 text-xs leading-relaxed text-[var(--text-secondary)] tabular-nums"
          >
            {tooltipLines.map((line, i) => (
              <div
                key={i}
                className={
                  i === 0
                    ? 'mb-1 flex items-center justify-between gap-2 font-mono font-semibold text-[var(--text-primary)]'
                    : 'whitespace-nowrap'
                }
              >
                <span>{line}</span>
                {i === 0 && pinnedIndex === activeIndex && (
                  <span className="inline-flex items-center gap-1 font-mono text-xs font-medium text-[var(--status-ok)]">
                    <Pin className="h-3 w-3" aria-hidden="true" />
                    已固定
                  </span>
                )}
              </div>
            ))}
          </div>
        )}
      </div>

      {/* Pinned Bucket Inspector Footer (flat hairline separator, zero nested card borders) */}
      {pinnedPoint && pinnedIndex !== null && (
        <div
          data-testid="pinned-bucket-inspector"
          className="flex flex-wrap items-center justify-between gap-3 border-t border-[var(--border-hairline)] pt-2.5 font-mono text-xs tabular-nums"
        >
          <div className="flex flex-wrap items-center gap-3">
            <span className="inline-flex items-center gap-1.5 font-semibold text-[var(--status-ok)]">
              <Pin className="h-3.5 w-3.5" aria-hidden="true" />
              <span>已固定时段 {formatBucketTime(pinnedPoint.t, rangeKey, true)}</span>
            </span>
            <span className="text-[var(--text-secondary)]">
              代理实省 <strong className="text-[var(--text-primary)]">{formatExactTokens(pinnedProxySaved)}</strong> tok
              {pinnedCompileSaved > 0 ? `（另：编译台缩减 ${formatExactTokens(pinnedCompileSaved)}）` : ''}
            </span>
            <span className="text-[var(--text-muted)]">
              原始 {formatExactTokens(pinnedOrig)} → 实发 {formatExactTokens(pinnedSent)} · 全量节省{' '}
              <strong className="text-[var(--accent-cyan)]">{pinnedRatio.toFixed(1)}%</strong>
            </span>
            <span className="text-[var(--text-muted)]">
              事件 {clampNonNegative(pinnedPoint.events)}
              {consumerUsdPer1M > 0 ? ` · 估算节省 ${formatSignedUsd(pinnedUsd)}` : ''}
            </span>
          </div>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => setPinnedIndex(null)}
            aria-label="取消固定时间桶"
          >
            <X className="h-3 w-3" aria-hidden="true" />
            <span>取消固定</span>
          </Button>
        </div>
      )}
    </div>
  );
}
