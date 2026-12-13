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

export function formatDisplayUsd(value: number): string {
  const num = Number.isFinite(value) ? value : 0;
  const abs = Math.abs(num);
  if (abs === 0) return '$0.00';
  if (abs >= 1) return formatSignedUsd(num, 2);
  if (abs >= 0.01) return formatSignedUsd(num, 3);
  return formatSignedUsd(num, 4);
}

export function formatBytes(bytes?: number): string {
  const n = Number(bytes || 0);
  if (!Number.isFinite(n) || n <= 0) return '0 B';
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

export function formatClockTime(timestampMs: number | null): string {
  if (!timestampMs || !Number.isFinite(timestampMs)) return '—';
  const d = new Date(timestampMs);
  const pad = (v: number) => String(v).padStart(2, '0');
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function formatDurationSeconds(totalSec?: number): string {
  const sec = Math.max(0, Math.floor(Number(totalSec) || 0));
  if (sec < 60) return `${sec}s`;
  const mins = Math.floor(sec / 60);
  const remSec = sec % 60;
  if (mins < 60) return remSec > 0 ? `${mins}m ${remSec}s` : `${mins}m`;
  const hrs = Math.floor(mins / 60);
  const remMin = mins % 60;
  return remMin > 0 ? `${hrs}h ${remMin}m` : `${hrs}h`;
}

export function formatPrecisionLabel(precision?: string): {
  label: string;
  tone: 'ok' | 'warn' | 'info' | 'neutral';
  description: string;
} {
  const norm = String(precision || '').toLowerCase();
  if (norm === 'exact') {
    return {
      label: '精确计量',
      tone: 'ok',
      description: '基于精确分词器 / 上游真实返回 Token 计量',
    };
  }
  if (norm === 'mixed') {
    return {
      label: '混合计量',
      tone: 'info',
      description: '上游实报与分词器 / 启发式估算混合计量',
    };
  }
  return {
    label: '估算计量',
    tone: 'neutral',
    description: '基于启发式 Token 估算与配置单价推算',
  };
}

export function formatMeteringTokenSource(source?: string): string {
  switch (String(source || '').toLowerCase()) {
    case 'provider':
      return '上游实报';
    case 'tokenizer':
      return 'Tokenizer 分词';
    case 'heuristic':
      return '启发式估算';
    case 'mixed':
      return '混合来源';
    default:
      return '未知';
  }
}

export function formatMeteringSavingsSource(source?: string): string {
  switch (String(source || '').toLowerCase()) {
    case 'derived':
      return '差值推导';
    case 'estimated':
      return '反事实估算';
    default:
      return '未知';
  }
}

export function formatMeteringPricingSource(source?: string): string {
  switch (String(source || '').toLowerCase()) {
    case 'model_snapshot':
      return '模型快照费率';
    case 'profile_estimate':
      return '方案默认费率估算';
    case 'mixed':
      return '混合费率';
    case 'partial_unknown':
      return '部分费率缺失';
    default:
      return '未配置费率';
  }
}

export function getOperatingCostCompleteness(source?: {
  operating_cost_complete?: boolean;
  unknown_operating_cost_calls?: number;
} | null): { incomplete: boolean; unknownCalls: number } {
  const unknownCalls = Math.max(0, Math.floor(Number(source?.unknown_operating_cost_calls) || 0));
  const incomplete = source?.operating_cost_complete === false || unknownCalls > 0;
  return { incomplete, unknownCalls };
}

export function formatIncompleteNetLabel(unknownCalls: number): string {
  return unknownCalls > 0
    ? `净节省（不含 ${unknownCalls.toLocaleString()} 次未定价编译调用）`
    : '净节省（不含未定价编译调用·上限估算）';
}

export function formatProxyModeMeta(mode?: string): {
  label: string;
  tone: 'ok' | 'warn' | 'neutral';
} {
  switch (String(mode || '').toLowerCase()) {
    case 'dry_run':
      return { label: 'Dry-Run 观察', tone: 'warn' };
    case 'passthrough':
      return { label: '仅透传', tone: 'neutral' };
    default:
      return { label: '实时压缩', tone: 'ok' };
  }
}

export function formatExperimentStateMeta(state?: string): {
  label: string;
  tone: 'ok' | 'warn' | 'info' | 'neutral';
} {
  switch (String(state || '').toLowerCase()) {
    case 'running':
      return { label: '进行中', tone: 'warn' };
    case 'completed':
      return { label: '已完成', tone: 'info' };
    default:
      return { label: '未运行', tone: 'neutral' };
  }
}
