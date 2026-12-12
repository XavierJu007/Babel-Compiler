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

export function computeBucketSavingsRatioPct(pt: SavingsPoint): number {
  const saved = clampNonNegative(pt.proxy_saved) + clampNonNegative(pt.compile_saved);
  const orig = clampNonNegative(pt.proxy_orig) + clampNonNegative(pt.compile_orig);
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

/**
 * Guarantees cumulative real vs dry-run end labels remain inside [minY, maxY]
 * and never collide with one another even when both hug baseBottom.
 */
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
      // Near baseBottom: push realY up or dryY up so neither clips below maxY.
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
  cumSaved: number,
  rangeKey: string,
  stepSeconds: number,
  consumerUsdPer1M = 0,
): string[] {
  const t0 = Number(pt.t) || 0;
  const step = Number(stepSeconds) || 60;
  const title = `${formatBucketTime(t0, rangeKey, true)} – ${formatBucketTime(t0 + step, rangeKey, rangeKey === '1h')}`;
  const proxySaved = clampNonNegative(pt.proxy_saved);
  const compileSaved = clampNonNegative(pt.compile_saved);
  const saved = proxySaved + compileSaved;
  const orig = clampNonNegative(pt.proxy_orig) + clampNonNegative(pt.compile_orig);
  const drySaved = clampNonNegative(pt.dry_run_saved);
  const dryOrig = clampNonNegative(pt.dry_run_orig);

  if (saved === 0 && drySaved === 0) {
    return [title, '该时段无节省记录', `累计节省 ${formatExactTokens(cumSaved)} tok`];
  }

  const lines = [title];
  if (saved > 0) {
    lines.push(
      `实际节省 ${formatExactTokens(saved)} tok (代理 ${formatExactTokens(proxySaved)} · 编译台 ${formatExactTokens(compileSaved)})`,
    );
    if (orig > 0) {
      const pct = (saved / orig) * 100;
      const usdSuffix =
        consumerUsdPer1M > 0 ? ` · 约 ${formatSignedUsd((saved * consumerUsdPer1M) / 1e6)}` : '';
      lines.push(
        `原始 ${formatExactTokens(orig)} → 实发 ${formatExactTokens(Math.max(0, orig - saved))} · 压缩 ${pct.toFixed(1)}%${usdSuffix}`,
      );
    }
  }
  lines.push(`累计节省 ${formatExactTokens(cumSaved)} tok`);
  if (drySaved > 0) {
    const suffix = dryOrig > 0 ? ` (${((drySaved / dryOrig) * 100).toFixed(1)}%)` : '';
    lines.push(`Dry-Run 潜在可省 ${formatExactTokens(drySaved)} tok${suffix}`);
  }
  return lines;
}
