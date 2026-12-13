import type { SavingsPoint } from '../../api/types';

export function clampNonNegative(value: unknown): number {
  const num = Number(value);
  if (!Number.isFinite(num) || num <= 0) return 0;
  return num;
}

export function formatCompactTokens(value: number): string {
  const safe = clampNonNegative(value);
  const stripTrailingZero = (formatted: string) => formatted.replace(/\.0$/, '');
  if (safe >= 1e9) return `${stripTrailingZero((safe / 1e9).toFixed(1))}B`;
  if (safe >= 1e6) return `${stripTrailingZero((safe / 1e6).toFixed(1))}M`;
  if (safe >= 1e3) return `${stripTrailingZero((safe / 1e3).toFixed(1))}K`;
  return String(Math.round(safe));
}

export function formatExactTokens(value: number): string {
  return Math.round(clampNonNegative(value)).toLocaleString('en-US');
}

export function formatSignedUsd(value: number, decimals = 4): string {
  const num = Number.isFinite(value) ? value : 0;
  const fixed = Math.abs(num).toFixed(decimals);
  const zeroPattern = `0.${'0'.repeat(decimals)}`;
  if (fixed === zeroPattern) return `$${zeroPattern}`;
  return num < 0 ? `-$${fixed}` : `$${fixed}`;
}

/**
 * Full-traffic proxy savings ratio for a single bucket (strictly proxy actual — never mixes compile workbench).
 */
export function computeBucketSavingsRatioPct(pt: SavingsPoint): number {
  const saved = clampNonNegative(pt.proxy_saved);
  const orig = clampNonNegative(pt.proxy_total_orig ?? pt.proxy_orig);
  if (orig <= 0) return 0;
  return Math.max(0, Math.min(100, (saved / orig) * 100));
}

export function computeDryRunRatioPct(pt: SavingsPoint): number {
  const saved = clampNonNegative(pt.dry_run_saved);
  const orig = clampNonNegative(pt.dry_run_orig);
  if (orig <= 0) return 0;
  return Math.max(0, Math.min(100, (saved / orig) * 100));
}

export function niceAxisCeiling(maxVal: number): number {
  if (!Number.isFinite(maxVal) || maxVal <= 4) return 4;
  const exp = Math.floor(Math.log10(maxVal));
  const base = Math.pow(10, exp);
  const frac = maxVal / base;
  for (const mult of [1, 2, 5, 10]) {
    if (frac <= mult) {
      return Math.max(4, mult * base);
    }
  }
  return Math.max(4, 10 * base);
}

export function formatBucketTime(unixSec: number, rangeKey: string, forTooltip: boolean): string {
  const d = new Date((Number(unixSec) || 0) * 1000);
  const pad = (v: number) => String(v).padStart(2, '0');
  const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  const h0 = `${pad(d.getHours())}:00`;
  const md = `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
  if (rangeKey === '1h') return hm;
  if (rangeKey === '24h') return forTooltip ? `${md} ${h0}` : h0;
  return forTooltip ? `${md} ${h0}` : md;
}

export function computeEndLabelPositions(
  rawRealY: number,
  rawDryY: number,
  minY: number,
  maxY: number,
  minGap = 16,
): { realY: number; dryY: number } {
  const clampY = (y: number) => Math.max(minY, Math.min(maxY, y));
  let realY = clampY(rawRealY);
  let dryY = clampY(rawDryY);

  if (Math.abs(dryY - realY) < minGap) {
    if (realY - minGap >= minY && realY >= maxY - minGap) {
      if (dryY <= realY) {
        dryY = realY - minGap;
      } else {
        realY = dryY - minGap;
      }
    } else if (realY + minGap <= maxY) {
      dryY = realY + minGap;
    } else {
      dryY = Math.max(minY, realY - minGap);
    }
  }

  return { realY: clampY(realY), dryY: clampY(dryY) };
}

export function clampTooltipLeft(
  anchorPx: number,
  containerWidth: number,
  tooltipWidth = 224,
  margin = 8,
): number {
  const safeWidth = Math.max(tooltipWidth + margin * 2, containerWidth || 0);
  const maxLeft = Math.max(margin, safeWidth - tooltipWidth - margin);
  const desired = anchorPx - tooltipWidth / 2;
  return Math.max(margin, Math.min(maxLeft, desired));
}

export function describeBucketTooltip(
  pt: SavingsPoint,
  cumProxySaved: number,
  rangeKey: string,
  stepSeconds: number,
  consumerUsdPer1M = 0,
): string[] {
  const t0 = Number(pt.t) || 0;
  const step = Number(stepSeconds) || 60;
  const title = `${formatBucketTime(t0, rangeKey, true)} – ${formatBucketTime(t0 + step, rangeKey, rangeKey === '1h')}`;
  const proxySaved = clampNonNegative(pt.proxy_saved);
  const proxyOrig = clampNonNegative(pt.proxy_total_orig ?? pt.proxy_orig);
  const compileSaved = clampNonNegative(pt.compile_saved);
  const drySaved = clampNonNegative(pt.dry_run_saved);
  const dryOrig = clampNonNegative(pt.dry_run_orig);

  if (proxySaved === 0 && proxyOrig === 0 && compileSaved === 0 && drySaved === 0) {
    return [title, '该时段无代理流量记录', `累计代理实省 ${formatExactTokens(cumProxySaved)} tok`];
  }

  const lines = [title];
  if (proxyOrig > 0 || proxySaved > 0) {
    const pct = proxyOrig > 0 ? (proxySaved / proxyOrig) * 100 : 0;
    const usdVal =
      typeof pt.net_saved_usd === 'number'
        ? pt.net_saved_usd
        : consumerUsdPer1M > 0
          ? (proxySaved * consumerUsdPer1M) / 1e6
          : 0;
    const usdSuffix = usdVal !== 0 ? ` · 净省 ${formatSignedUsd(usdVal)}` : '';
    lines.push(`实际代理节省 ${formatExactTokens(proxySaved)} tok（全量 ${pct.toFixed(1)}%${usdSuffix}）`);
    if (proxyOrig > 0) {
      lines.push(
        `代理原始 ${formatExactTokens(proxyOrig)} → 实发 ${formatExactTokens(Math.max(0, proxyOrig - proxySaved))}`,
      );
    }
  }
  lines.push(`累计代理实省 ${formatExactTokens(cumProxySaved)} tok`);
  if (compileSaved > 0) {
    lines.push(`编译台文本缩减 ${formatExactTokens(compileSaved)} tok（独立统计）`);
  }
  if (drySaved > 0) {
    const suffix = dryOrig > 0 ? ` (${((drySaved / dryOrig) * 100).toFixed(1)}%)` : '';
    lines.push(`Dry-Run 潜在可省 ${formatExactTokens(drySaved)} tok${suffix}`);
  }
  return lines;
}
