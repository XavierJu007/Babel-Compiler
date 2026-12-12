import { useEffect, useMemo, useRef, useState } from 'react';
import type { SavingsRange, SavingsSeries } from '../../api/types';
import EmptyState from '../ui/EmptyState';
import {
  clampNonNegative,
  clampTooltipLeft,
  computeEndLabelPositions,
  describeBucketTooltip,
  formatBucketTime,
  formatCompactTokens,
  niceAxisCeiling,
} from './chartUtils';

export interface SavingsChartProps {
  series: SavingsSeries;
  mode: 'cumulative' | 'detail';
  range: SavingsRange;
}

const SVG_W = 960;
const SVG_H = 320;
const PAD = { left: 64, right: 24, top: 24, bottom: 40 };
const PLOT_W = SVG_W - PAD.left - PAD.right;
const PLOT_H = SVG_H - PAD.top - PAD.bottom;
const BASE_BOTTOM = PAD.top + PLOT_H;
const TOOLTIP_WIDTH = 264;

export default function SavingsChart({ series, mode, range }: SavingsChartProps) {
  const containerRef = useRef<HTMLDivElement>(null);
  const [containerWidth, setContainerWidth] = useState<number>(SVG_W);
  const [activeIndex, setActiveIndex] = useState<number | null>(null);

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
    setActiveIndex(null);
  }, [series, mode, range]);

  const points = useMemo(() => (Array.isArray(series?.points) ? series.points : []), [series?.points]);

  const computed = useMemo(() => {
    const cum: number[] = [];
    const dcum: number[] = [];
    let runReal = 0;
    let runDry = 0;
    let maxBucket = 0;
    let nonZeroCount = 0;
    let hasDryRun = false;
    let hasAnyData = false;

    for (const pt of points) {
      const pSaved = clampNonNegative(pt.proxy_saved);
      const cSaved = clampNonNegative(pt.compile_saved);
      const drSaved = clampNonNegative(pt.dry_run_saved);
      const realSaved = pSaved + cSaved;
      if (drSaved > 0) hasDryRun = true;
      if (realSaved > 0 || drSaved > 0) {
        nonZeroCount += 1;
        hasAnyData = true;
      }
      if (realSaved > maxBucket) maxBucket = realSaved;
      if (drSaved > maxBucket) maxBucket = drSaved;
      runReal += realSaved;
      runDry += drSaved;
      cum.push(runReal);
      dcum.push(runDry);
    }

    const rawMax =
      mode === 'cumulative'
        ? Math.max(cum[cum.length - 1] || 0, dcum[dcum.length - 1] || 0)
        : maxBucket;
    const yMax = niceAxisCeiling(rawMax);
    return { cum, dcum, hasDryRun, hasAnyData, nonZeroCount, yMax };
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
  const labelStep = rangeKey === '1h' ? Math.max(1, Math.floor(points.length / 6)) : Math.max(1, Math.floor(points.length / 6));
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

  const finalCum = computed.cum[computed.cum.length - 1] || 0;
  const finalDry = computed.dcum[computed.dcum.length - 1] || 0;
  const endLabels = computeEndLabelPositions(
    yFor(finalCum) - 8,
    yFor(finalDry) - 8,
    PAD.top + 12,
    BASE_BOTTOM - 6,
    16,
  );

  const activePoint = activeIndex !== null ? points[activeIndex] : undefined;
  const activeCx = activeIndex !== null ? PAD.left + (activeIndex + 0.5) * slotW : 0;
  const effectiveWidth = containerRef.current?.clientWidth || containerWidth || SVG_W;
  const effectiveTooltipWidth =
    effectiveWidth > 0 ? Math.min(TOOLTIP_WIDTH, Math.max(180, effectiveWidth - 16)) : TOOLTIP_WIDTH;
  const anchorPx = (activeCx / SVG_W) * effectiveWidth;
  const tooltipLeft = clampTooltipLeft(anchorPx, effectiveWidth, effectiveTooltipWidth, 8);
  const tooltipLines =
    activePoint && activeIndex !== null
      ? describeBucketTooltip(activePoint, computed.cum[activeIndex] || 0, rangeKey, stepSeconds)
      : [];

  return (
    <div className="space-y-2.5">
      {/* Legend */}
      <div className="flex flex-wrap items-center gap-4 text-xs text-[var(--text-muted)]">
        {mode === 'cumulative' ? (
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2.5 w-2.5 rounded-[2px] bg-[var(--accent-primary)]" aria-hidden="true" />
            <span>实际节省（累计）</span>
          </span>
        ) : (
          <>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-[2px] bg-[var(--accent-primary)]" aria-hidden="true" />
              <span>代理实省</span>
            </span>
            <span className="inline-flex items-center gap-1.5">
              <span className="h-2.5 w-2.5 rounded-[2px] bg-[var(--accent-cyan)]" aria-hidden="true" />
              <span>编译台</span>
            </span>
          </>
        )}
        {computed.hasDryRun && (
          <span className="inline-flex items-center gap-1.5">
            <span className="h-2.5 w-2.5 rounded-[2px] bg-[var(--status-warn)]" aria-hidden="true" />
            <span>Dry-Run 潜在（仅测算）</span>
          </span>
        )}
      </div>

      {/* Interactive SVG Canvas */}
      <div
        ref={containerRef}
        className="relative w-full overflow-hidden rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-2"
        onMouseLeave={() => setActiveIndex(null)}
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
          </defs>

          {/* 5 Horizontal Grid Lines & Y-Axis Ticks */}
          {[0, 1, 2, 3, 4].map((step) => {
            const frac = step / 4;
            const y = PAD.top + PLOT_H * (1 - frac);
            const tickLabel = formatCompactTokens(computed.yMax * frac);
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
                  fontSize="11"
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
                const realSaved = clampNonNegative(pt.proxy_saved) + clampNonNegative(pt.compile_saved);
                if (realSaved <= 0) return null;
                const cx = PAD.left + (idx + 0.5) * slotW;
                return (
                  <circle
                    key={`dot-${idx}`}
                    cx={cx.toFixed(1)}
                    cy={yFor(computed.cum[idx]).toFixed(1)}
                    r={3}
                    fill="var(--accent-cyan)"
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
                fontSize="11"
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
                    fontSize="11"
                    fontWeight="600"
                    fontFamily="var(--font-mono)"
                  >
                    {`潜在 ${formatCompactTokens(finalDry)}`}
                  </text>
                </>
              )}
            </g>
          ) : (
            <g>
              {points.map((pt, idx) => {
                const cx = PAD.left + (idx + 0.5) * slotW;
                const realW = computed.hasDryRun ? Math.max(2, slotW * 0.42) : Math.max(2, slotW * 0.62);
                const dryW = Math.max(2, slotW * 0.42);
                const bx = computed.hasDryRun ? cx - slotW * 0.44 : cx - realW / 2;

                const pSaved = clampNonNegative(pt.proxy_saved);
                const cSaved = clampNonNegative(pt.compile_saved);
                const drSaved = clampNonNegative(pt.dry_run_saved);

                const pH = (pSaved / computed.yMax) * PLOT_H;
                const cH = (cSaved / computed.yMax) * PLOT_H;
                const drH = (drSaved / computed.yMax) * PLOT_H;
                const realTotal = pSaved + cSaved;

                return (
                  <g key={`bar-${idx}`}>
                    {pH > 0 && (
                      <rect
                        x={bx.toFixed(1)}
                        y={(BASE_BOTTOM - pH).toFixed(1)}
                        width={realW.toFixed(1)}
                        height={pH.toFixed(1)}
                        rx={2}
                        fill="var(--accent-primary)"
                      />
                    )}
                    {cH > 0 && (
                      <rect
                        x={bx.toFixed(1)}
                        y={(BASE_BOTTOM - pH - cH).toFixed(1)}
                        width={realW.toFixed(1)}
                        height={cH.toFixed(1)}
                        rx={2}
                        fill="var(--accent-cyan)"
                      />
                    )}
                    {computed.hasDryRun && drH > 0 && (
                      <rect
                        x={(cx + slotW * 0.02).toFixed(1)}
                        y={(BASE_BOTTOM - drH).toFixed(1)}
                        width={dryW.toFixed(1)}
                        height={drH.toFixed(1)}
                        rx={2}
                        fill="var(--status-warn)"
                        opacity={0.85}
                      />
                    )}
                    {computed.nonZeroCount <= 12 && realTotal > 0 && (
                      <text
                        x={(bx + realW / 2).toFixed(1)}
                        y={Math.max(PAD.top + 10, BASE_BOTTOM - pH - cH - 5).toFixed(1)}
                        textAnchor="middle"
                        fill="var(--text-secondary)"
                        fontSize="10"
                        fontFamily="var(--font-mono)"
                      >
                        {formatCompactTokens(realTotal)}
                      </text>
                    )}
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
                fontSize="11"
                fontFamily="var(--font-mono)"
              >
                {formatBucketTime(pt.t, rangeKey, false)}
              </text>
            );
          })}

          {/* Hover / Focus Guide Line */}
          {activeIndex !== null && (
            <line
              x1={activeCx.toFixed(1)}
              y1={PAD.top}
              x2={activeCx.toFixed(1)}
              y2={BASE_BOTTOM}
              stroke="var(--accent-cyan)"
              strokeWidth={1}
              strokeDasharray="3 3"
            />
          )}

          {/* Accessible Keyboard-Focusable & Mouse-Interactive Hit Slots */}
          {points.map((pt, idx) => {
            const slotX = PAD.left + idx * slotW;
            const timeLabel = formatBucketTime(pt.t, rangeKey, true);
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
                aria-label={`时间桶 ${timeLabel}，累计节省 ${formatCompactTokens(computed.cum[idx] || 0)}`}
                onMouseEnter={() => setActiveIndex(idx)}
                onFocus={() => setActiveIndex(idx)}
                onClick={() => setActiveIndex(idx)}
                onKeyDown={(e) => {
                  if (e.key === 'Escape') {
                    setActiveIndex(null);
                  } else if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    setActiveIndex(idx);
                  }
                }}
                className="cursor-crosshair focus:outline-none"
              />
            );
          })}
        </svg>

        {/* Clamped HTML Tooltip */}
        {activeIndex !== null && tooltipLines.length > 0 && (
          <div
            role="status"
            data-testid="savings-chart-tooltip"
            style={{
              left: `${tooltipLeft}px`,
              width: `${effectiveTooltipWidth}px`,
              top: '12px',
              boxShadow: 'var(--shadow-popover)',
            }}
            className="pointer-events-none absolute z-10 rounded-[4px] border border-[var(--border-strong)] bg-[var(--bg-surface)] px-2.5 py-2 text-xs leading-relaxed text-[var(--text-secondary)] tabular-nums"
          >
            {tooltipLines.map((line, i) => (
              <div
                key={i}
                className={i === 0 ? 'mb-1 font-mono font-semibold text-[var(--text-primary)]' : ''}
              >
                {line}
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
