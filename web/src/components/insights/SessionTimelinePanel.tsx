import { useMemo } from 'react';
import { Activity } from 'lucide-react';
import type { SessionReport, SessionSummary, SessionTurnPoint } from '../../api/types';
import {
  clampNonNegative,
  formatCompactTokens,
  formatDisplayUsd,
  formatExactTokens,
} from '../../shared/formatting/tokens';
import Button from '../ui/Button';
import EmptyState from '../ui/EmptyState';
import Skeleton from '../ui/Skeleton';
import StatusTag, { type StatusTone } from '../ui/StatusTag';

export interface SessionTimelinePanelProps {
  report: SessionReport | null;
  rangeLabel: string;
  loading: boolean;
  refreshing?: boolean;
  error?: string | null;
  isPreviousData?: boolean;
  requestedRangeLabel?: string;
  onRetry?: () => void;
}

function finitePct(value: unknown): number {
  const n = Number(value);
  if (!Number.isFinite(n) || n < 0) return 0;
  return Math.min(100, n);
}

function finiteNonNegativePct(value: unknown): number {
  const n = Number(value);
  if (!Number.isFinite(n) || n < 0) return 0;
  return n;
}

function formatProtocolLabel(protocol: string): string {
  const norm = String(protocol || '').trim().toLowerCase();
  if (!norm) return 'unknown';
  return norm;
}

function formatWatermarkMeta(
  level: string,
  estimatedTurnsRemaining: number,
): { tone: StatusTone; label: string; barColor: string; textColorClass: string } {
  const norm = String(level || '').trim().toLowerCase();
  const hasRemaining = Number.isFinite(estimatedTurnsRemaining) && estimatedTurnsRemaining >= 0;
  const remSuffix = hasRemaining ? ` · 预计剩 ${Math.round(estimatedTurnsRemaining)} 轮` : '';

  if (norm === 'critical') {
    return {
      tone: 'error',
      label: `爆窗预警${remSuffix}`,
      barColor: 'var(--status-error)',
      textColorClass: 'text-[var(--status-error)]',
    };
  }
  if (norm === 'warn') {
    return {
      tone: 'warn',
      label: `接近上限${remSuffix}`,
      barColor: 'var(--status-warn)',
      textColorClass: 'text-[var(--status-warn)]',
    };
  }
  return {
    tone: 'ok',
    label: '水位正常',
    barColor: 'var(--status-ok)',
    textColorClass: 'text-[var(--status-ok)]',
  };
}

interface SparklineGeometry {
  origPointsAttr: string;
  sentPointsAttr: string;
  sentAreaAttr: string;
  lastSentX: number;
  lastSentY: number;
  maxTokens: number;
}

function buildSparklineGeometry(points: SessionTurnPoint[]): SparklineGeometry | null {
  if (!points.length) return null;

  const width = 200;
  const height = 44;
  const padX = 4;
  const padY = 5;
  const plotW = width - padX * 2;
  const plotH = height - padY * 2;
  const baselineY = height - padY;

  let maxTokens = 1;
  for (const pt of points) {
    const orig = clampNonNegative(pt.orig_tokens);
    const sent = clampNonNegative(pt.sent_tokens);
    if (orig > maxTokens) maxTokens = orig;
    if (sent > maxTokens) maxTokens = sent;
  }

  const yFor = (val: number): number => {
    const ratio = Math.max(0, Math.min(1, clampNonNegative(val) / maxTokens));
    return Number((padY + (1 - ratio) * plotH).toFixed(1));
  };

  if (points.length === 1) {
    const origY = yFor(points[0].orig_tokens);
    const sentY = yFor(points[0].sent_tokens);
    const x1 = padX;
    const x2 = width - padX;
    return {
      origPointsAttr: `${x1},${origY} ${x2},${origY}`,
      sentPointsAttr: `${x1},${sentY} ${x2},${sentY}`,
      sentAreaAttr: `${x1},${baselineY} ${x1},${sentY} ${x2},${sentY} ${x2},${baselineY}`,
      lastSentX: x2,
      lastSentY: sentY,
      maxTokens,
    };
  }

  const origCoords: string[] = [];
  const sentCoords: string[] = [];
  let lastSentX = padX;
  let lastSentY = baselineY;

  for (let i = 0; i < points.length; i++) {
    const x = Number((padX + (i / (points.length - 1)) * plotW).toFixed(1));
    const origY = yFor(points[i].orig_tokens);
    const sentY = yFor(points[i].sent_tokens);
    origCoords.push(`${x},${origY}`);
    sentCoords.push(`${x},${sentY}`);
    lastSentX = x;
    lastSentY = sentY;
  }

  const firstX = padX;
  const sentAreaAttr = `${firstX},${baselineY} ${sentCoords.join(' ')} ${lastSentX},${baselineY}`;

  return {
    origPointsAttr: origCoords.join(' '),
    sentPointsAttr: sentCoords.join(' '),
    sentAreaAttr,
    lastSentX,
    lastSentY,
    maxTokens,
  };
}

function SessionContextSparkline({
  points,
  accentColor,
  peakTokens,
  sessionLabel,
}: {
  points: SessionTurnPoint[];
  accentColor: string;
  peakTokens: number;
  sessionLabel: string;
}) {
  const geom = useMemo(() => buildSparklineGeometry(points), [points]);

  if (!geom) {
    return (
      <div
        data-testid="session-sparkline-empty"
        className="flex h-11 items-center justify-center rounded-[4px] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-muted)]"
      >
        暂无轮次曲线
      </div>
    );
  }

  return (
    <div className="min-w-0 space-y-1">
      <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-xs text-[var(--text-muted)] tabular-nums">
        <div className="flex items-center gap-2.5">
          <span className="inline-flex items-center gap-1">
            <span
              className="inline-block h-0.5 w-3 border-t border-dashed border-[var(--text-muted)]"
              aria-hidden="true"
            />
            <span>原始</span>
          </span>
          <span className="inline-flex items-center gap-1">
            <span
              className="inline-block h-1.5 w-2.5 rounded-[2px]"
              style={{ backgroundColor: accentColor }}
              aria-hidden="true"
            />
            <span>实发</span>
          </span>
        </div>
        <span>峰值 {formatCompactTokens(Math.max(peakTokens, geom.maxTokens))}</span>
      </div>
      <div className="overflow-hidden rounded-[4px] bg-[var(--bg-inset)] px-1 py-0.5">
        <svg
          data-testid="session-sparkline-svg"
          role="img"
          aria-label={`${sessionLabel} 上下文增长趋势（原始 vs 实发，共 ${points.length} 轮）`}
          viewBox="0 0 200 44"
          className="block h-11 w-full"
          preserveAspectRatio="none"
        >
          <line x1="4" y1="39" x2="196" y2="39" stroke="var(--border-subtle)" strokeWidth="1" />
          <polygon points={geom.sentAreaAttr} fill={accentColor} fillOpacity="0.12" />
          <polyline
            data-testid="sparkline-orig-line"
            points={geom.origPointsAttr}
            fill="none"
            stroke="var(--text-muted)"
            strokeWidth="1.5"
            strokeDasharray="3 2"
            vectorEffect="non-scaling-stroke"
          />
          <polyline
            data-testid="sparkline-sent-line"
            points={geom.sentPointsAttr}
            fill="none"
            stroke={accentColor}
            strokeWidth="1.75"
            vectorEffect="non-scaling-stroke"
          />
          <rect
            x={Math.max(2, geom.lastSentX - 2)}
            y={Math.max(2, geom.lastSentY - 2)}
            width="4"
            height="4"
            rx="1"
            fill={accentColor}
          />
        </svg>
      </div>
    </div>
  );
}

function SessionTimelineRow({ session }: { session: SessionSummary }) {
  const watermark = formatWatermarkMeta(session.watermark_level, session.estimated_turns_remaining);
  const displayUtilPct = finiteNonNegativePct(session.window_utilization_pct);
  const barUtilPct = Math.min(100, displayUtilPct);
  const cacheRatePct = finitePct(session.cache_hit_rate_pct);
  const fastTierRatePct = finitePct(session.fast_tier_rate_pct);
  const savingsRatePct = finitePct(session.savings_rate_pct);
  const latestTokens = clampNonNegative(session.latest_context_tokens);
  const windowTokens = clampNonNegative(session.context_window_tokens);
  const peakTokens = clampNonNegative(session.peak_context_tokens);
  const savedTokens = clampNonNegative(session.total_saved_tokens);
  const turns = Math.max(0, Math.round(Number(session.turns) || 0));
  const guardAlerts = Math.max(0, Math.round(Number(session.guard_alert_turns) || 0));
  const points = Array.isArray(session.points) ? session.points : [];

  const clientName = session.client_name?.trim() || '未知客户端';
  const modelName = session.model?.trim() || '未知模型';
  const protocolLabel = formatProtocolLabel(session.protocol);
  const sessionLabel = `${clientName} · ${modelName}`;

  return (
    <div
      data-testid="session-timeline-row"
      data-watermark={session.watermark_level}
      className="space-y-2.5 px-4 py-3.5 transition-colors hover:bg-[var(--bg-surface-2)]/30"
    >
      {/* Row Header: Identity + Watermark Tag */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <span className="truncate text-[13px] font-semibold text-[var(--text-primary)]">
            {clientName}
          </span>
          <span className="min-w-0 break-all font-mono text-xs text-[var(--text-secondary)]">
            {modelName}
          </span>
          <span
            data-testid="session-protocol-tag"
            className="inline-flex items-center rounded-[4px] bg-[var(--bg-surface-2)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-secondary)]"
          >
            {protocolLabel}
          </span>
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            {turns} 轮
          </span>
          {session.session_id && (
            <span className="font-mono text-xs text-[var(--text-faint)]">
              #{session.session_id}
            </span>
          )}
        </div>

        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5 sm:shrink-0">
          {guardAlerts > 0 && (
            <StatusTag tone="error" label={`护栏告警 ${guardAlerts} 轮`} />
          )}
          <StatusTag
            data-testid="session-watermark-tag"
            tone={watermark.tone}
            label={watermark.label}
          />
        </div>
      </div>

      {/* Row Body: Utilization Meter + Sparkline */}
      <div className="grid grid-cols-1 gap-3 lg:grid-cols-[minmax(0,1fr)_220px] lg:items-center">
        <div className="min-w-0 space-y-2">
          {/* Context Window Utilization Meter */}
          <div className="space-y-1">
            <div className="flex flex-wrap items-baseline justify-between gap-2 font-mono text-xs tabular-nums">
              <span
                data-testid="session-context-ratio"
                className="text-[var(--text-secondary)]"
                title={`当前上下文 ${formatExactTokens(latestTokens)} / 窗口 ${formatExactTokens(windowTokens)} tok · 峰值 ${formatExactTokens(peakTokens)} tok`}
              >
                上下文水位 {formatCompactTokens(latestTokens)} /{' '}
                {windowTokens > 0 ? formatCompactTokens(windowTokens) : '—'} tok
              </span>
              <span
                data-testid="session-utilization-pct"
                className={`font-semibold ${watermark.textColorClass}`}
              >
                {displayUtilPct.toFixed(1)}%
              </span>
            </div>

            <div
              data-testid="session-utilization-meter"
              role="progressbar"
              aria-label={`${sessionLabel} 上下文窗口使用率`}
              aria-valuenow={Number(barUtilPct.toFixed(1))}
              aria-valuemin={0}
              aria-valuemax={100}
              className="h-2 w-full overflow-hidden rounded-[2px] bg-[var(--bg-inset)]"
            >
              <div
                className="h-full transition-[width] duration-200"
                style={{
                  width: `${barUtilPct > 0 ? Math.max(1.5, barUtilPct).toFixed(2) : '0'}%`,
                  backgroundColor: watermark.barColor,
                }}
              />
            </div>
          </div>

          {/* Per-Session Telemetry Metrics Strip */}
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            <span>
              缓存命中 <strong className="font-medium text-[var(--text-secondary)]">{cacheRatePct.toFixed(1)}%</strong>
            </span>
            <span>
              快模型分流 <strong className="font-medium text-[var(--text-secondary)]">{fastTierRatePct.toFixed(1)}%</strong>
            </span>
            <span>
              已省{' '}
              <strong className="font-medium text-[var(--status-ok)]">
                {formatCompactTokens(savedTokens)} tok
              </strong>{' '}
              ({savingsRatePct.toFixed(1)}%)
            </span>
            <span>
              净省{' '}
              <strong
                className={`font-medium ${
                  session.net_saved_usd > 0 ? 'text-[var(--status-ok)]' : 'text-[var(--text-secondary)]'
                }`}
              >
                {formatDisplayUsd(session.net_saved_usd)}
              </strong>
            </span>
          </div>
        </div>

        <SessionContextSparkline
          points={points}
          accentColor={watermark.barColor}
          peakTokens={peakTokens}
          sessionLabel={sessionLabel}
        />
      </div>
    </div>
  );
}

export default function SessionTimelinePanel({
  report,
  rangeLabel,
  loading,
  refreshing = false,
  error = null,
  isPreviousData = false,
  requestedRangeLabel,
  onRetry,
}: SessionTimelinePanelProps) {
  const sessions = useMemo(
    () => (Array.isArray(report?.sessions) ? report.sessions : []),
    [report?.sessions],
  );
  const activeSessions = clampNonNegative(report?.active_sessions);
  const sessionsTotal = clampNonNegative(report?.sessions_total);
  const watermarkAlerts = clampNonNegative(report?.watermark_alerts);
  const hasSessions = sessions.length > 0;

  return (
    <section
      aria-label="会话时间线与上下文水位"
      data-testid="session-timeline-panel"
      className="babel-hairline-panel overflow-hidden"
    >
      {/* Flat Hairline Header */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <Activity className="h-4 w-4 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
          <span className="font-mono text-xs font-medium tracking-wider text-[var(--text-muted)]">
            AGENT SESSIONS
          </span>
          <span className="text-xs text-[var(--text-muted)]" aria-hidden="true">
            ·
          </span>
          <h2 className="m-0 text-balance text-[15px] font-semibold text-[var(--text-primary)]">
            会话时间线与上下文水位
          </h2>
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            ({rangeLabel})
          </span>
        </div>

        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 font-mono text-xs tabular-nums sm:shrink-0">
          {!report && !loading && (
            <span className="font-sans text-xs text-[var(--text-muted)]">
              追踪 Coding Agent 多轮上下文增长与爆窗水位
            </span>
          )}
          {isPreviousData && refreshing && requestedRangeLabel && (
            <span className="text-[var(--accent-cyan)]">切换至 {requestedRangeLabel}…</span>
          )}
          {isPreviousData && !refreshing && error && (
            <span className="inline-flex items-center gap-1.5 text-[var(--status-warn)]">
              <span>切换失败，仍显示 {rangeLabel}</span>
              {onRetry && (
                <button
                  type="button"
                  onClick={onRetry}
                  className="underline hover:text-[var(--text-primary)]"
                >
                  重试
                </button>
              )}
            </span>
          )}
        </div>
      </div>

      {/* Summary KPI Header (flat 3-column hairline bar, zero nested cards) */}
      {report && (
        <div
          data-testid="session-timeline-summary"
          className="grid grid-cols-1 gap-3 border-b border-[var(--border-hairline)] px-4 py-3 sm:grid-cols-3"
        >
          <div className="min-w-0 space-y-0.5">
            <div className="text-xs text-[var(--text-muted)]">活跃会话数</div>
            <div className="flex flex-wrap items-baseline gap-1.5 font-mono tabular-nums">
              <span
                data-testid="session-kpi-active"
                className="text-base font-semibold text-[var(--status-ok)]"
              >
                {activeSessions.toLocaleString()}
              </span>
              <span className="font-sans text-xs text-[var(--text-muted)]">近 15 分钟活跃</span>
            </div>
          </div>

          <div className="min-w-0 space-y-0.5">
            <div className="text-xs text-[var(--text-muted)]">总会话数</div>
            <div className="flex flex-wrap items-baseline gap-1.5 font-mono tabular-nums">
              <span
                data-testid="session-kpi-total"
                className="text-base font-semibold text-[var(--text-primary)]"
              >
                {sessionsTotal.toLocaleString()}
              </span>
              <span className="font-sans text-xs text-[var(--text-muted)]">{rangeLabel}追踪</span>
            </div>
          </div>

          <div className="min-w-0 space-y-0.5">
            <div className="text-xs text-[var(--text-muted)]">水位预警数</div>
            <div className="flex flex-wrap items-baseline gap-1.5 font-mono tabular-nums">
              <span
                data-testid="session-kpi-alerts"
                className={`text-base font-semibold ${
                  watermarkAlerts > 0 ? 'text-[var(--status-warn)]' : 'text-[var(--text-primary)]'
                }`}
              >
                {watermarkAlerts.toLocaleString()}
              </span>
              <span className="font-sans text-xs text-[var(--text-muted)]">
                {watermarkAlerts > 0 ? '接近上限 / 爆窗预警' : '全部水位正常'}
              </span>
            </div>
          </div>
        </div>
      )}

      {/* Body */}
      {loading && !report ? (
        <div className="p-4">
          <Skeleton lines={4} />
        </div>
      ) : !hasSessions ? (
        <div className="p-4" data-testid="session-timeline-empty">
          <EmptyState
            headingAs="h3"
            title={error && !report ? '会话时间线暂不可用' : '该时间窗口暂无活跃 Agent 会话'}
            description={
              error && !report
                ? '当前服务暂未返回会话水位遥测数据，可能正在初始化或端点尚未启用，可稍后重试。'
                : '当 Claude Code、Codex CLI 或 Gemini CLI 等客户端流量经过代理后，将在此按会话实时追踪上下文增长曲线、窗口占用水位与预计剩余轮次。'
            }
            action={
              error && !report && onRetry ? (
                <Button size="sm" variant="secondary" onClick={onRetry}>
                  重试加载会话
                </Button>
              ) : undefined
            }
          />
        </div>
      ) : (
        <div className="divide-y divide-[var(--border-subtle)]">
          {sessions.map((session) => (
            <SessionTimelineRow key={session.session_id} session={session} />
          ))}
        </div>
      )}
    </section>
  );
}
