import { fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type { SessionReport } from '../../api/types';
import SessionTimelinePanel from './SessionTimelinePanel';

const SAMPLE_REPORT: SessionReport = {
  range: '24h',
  sessions_total: 3,
  active_sessions: 2,
  watermark_alerts: 2,
  updated_at: '2026-12-25T11:20:00Z',
  sessions: [
    {
      session_id: 'a1b2c3d4e5f6',
      client_name: 'Claude Code',
      protocol: 'anthropic',
      model: 'claude-sonnet-4',
      context_window_tokens: 200000,
      started_at: '2026-12-25T10:30:00Z',
      last_seen_at: '2026-12-25T11:19:00Z',
      turns: 14,
      latest_context_tokens: 176000,
      peak_context_tokens: 176000,
      window_utilization_pct: 88.0,
      avg_tokens_per_turn: 12500,
      estimated_turns_remaining: 1,
      watermark_level: 'critical',
      cache_hit_turns: 11,
      cache_hit_rate_pct: 78.6,
      fast_tier_turns: 3,
      fast_tier_rate_pct: 21.4,
      guard_alert_turns: 1,
      total_original_tokens: 420000,
      total_saved_tokens: 148000,
      savings_rate_pct: 35.2,
      net_saved_usd: 0.444,
      points: [
        {
          turn: 1,
          timestamp: '2026-12-25T10:30:00Z',
          orig_tokens: 32000,
          sent_tokens: 24000,
          saved_tokens: 8000,
          cached_tokens: 0,
          fast_tier: false,
          guard_alert: false,
          outcome: 'adopted',
        },
        {
          turn: 2,
          timestamp: '2026-12-25T10:45:00Z',
          orig_tokens: 110000,
          sent_tokens: 82000,
          saved_tokens: 28000,
          cached_tokens: 60000,
          fast_tier: false,
          guard_alert: false,
          outcome: 'adopted',
        },
        {
          turn: 3,
          timestamp: '2026-12-25T11:19:00Z',
          orig_tokens: 224000,
          sent_tokens: 176000,
          saved_tokens: 48000,
          cached_tokens: 120000,
          fast_tier: false,
          guard_alert: true,
          outcome: 'adopted',
        },
      ],
    },
    {
      session_id: 'f6e5d4c3b2a1',
      client_name: 'Codex CLI',
      protocol: 'responses',
      model: 'gpt-5.2-codex',
      context_window_tokens: 272000,
      started_at: '2026-12-25T10:50:00Z',
      last_seen_at: '2026-12-25T11:15:00Z',
      turns: 9,
      latest_context_tokens: 198000,
      peak_context_tokens: 198000,
      window_utilization_pct: 72.8,
      avg_tokens_per_turn: 18500,
      estimated_turns_remaining: 4,
      watermark_level: 'warn',
      cache_hit_turns: 6,
      cache_hit_rate_pct: 66.7,
      fast_tier_turns: 2,
      fast_tier_rate_pct: 22.2,
      guard_alert_turns: 0,
      total_original_tokens: 260000,
      total_saved_tokens: 62000,
      savings_rate_pct: 23.8,
      net_saved_usd: 0.186,
      points: [
        {
          turn: 1,
          timestamp: '2026-12-25T10:50:00Z',
          orig_tokens: 85000,
          sent_tokens: 68000,
          saved_tokens: 17000,
          cached_tokens: 40000,
          fast_tier: true,
          guard_alert: false,
          outcome: 'adopted',
        },
      ],
    },
    {
      session_id: '112233445566',
      client_name: 'Gemini CLI',
      protocol: 'gemini',
      model: 'gemini-2.5-pro',
      context_window_tokens: 1048576,
      started_at: '2026-12-25T09:00:00Z',
      last_seen_at: '2026-12-25T09:20:00Z',
      turns: 4,
      latest_context_tokens: 48000,
      peak_context_tokens: 52000,
      window_utilization_pct: 4.6,
      avg_tokens_per_turn: 12000,
      estimated_turns_remaining: -1,
      watermark_level: 'ok',
      cache_hit_turns: 2,
      cache_hit_rate_pct: 50.0,
      fast_tier_turns: 0,
      fast_tier_rate_pct: 0.0,
      guard_alert_turns: 0,
      total_original_tokens: 64000,
      total_saved_tokens: 16000,
      savings_rate_pct: 25.0,
      net_saved_usd: 0.048,
      points: [],
    },
  ],
};

describe('SessionTimelinePanel', () => {
  it('renders graceful empty and unavailable states with retry support', () => {
    const onRetry = vi.fn();
    const { rerender } = render(
      <SessionTimelinePanel
        report={{
          range: '24h',
          sessions_total: 0,
          active_sessions: 0,
          watermark_alerts: 0,
          sessions: [],
          updated_at: '2026-12-25T11:20:00Z',
        }}
        rangeLabel="近 24 小时"
        loading={false}
        error={null}
      />,
    );

    expect(screen.getByTestId('session-kpi-active')).toHaveTextContent('0');
    expect(screen.getByTestId('session-kpi-total')).toHaveTextContent('0');
    expect(screen.getByTestId('session-kpi-alerts')).toHaveTextContent('0');
    expect(screen.getByTestId('session-timeline-empty')).toHaveTextContent('该时间窗口暂无活跃 Agent 会话');

    rerender(
      <SessionTimelinePanel
        report={null}
        rangeLabel="近 24 小时"
        loading={false}
        error="HTTP 404"
        onRetry={onRetry}
      />,
    );

    expect(screen.getByTestId('session-timeline-empty')).toHaveTextContent('会话时间线暂不可用');
    fireEvent.click(screen.getByRole('button', { name: '重试加载会话' }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it('renders KPI summary, watermark StatusTags, utilization meters, sparklines, and telemetry metrics without nested cards', () => {
    render(
      <SessionTimelinePanel
        report={SAMPLE_REPORT}
        rangeLabel="近 24 小时"
        loading={false}
        error={null}
      />,
    );

    const panel = screen.getByTestId('session-timeline-panel');
    expect(panel).toHaveTextContent('AGENT SESSIONS');
    expect(within(panel).getByRole('heading', { level: 2, name: '会话时间线与上下文水位' })).toBeInTheDocument();
    expect(within(panel).getByTestId('session-kpi-active')).toHaveTextContent('2');
    expect(within(panel).getByTestId('session-kpi-total')).toHaveTextContent('3');
    expect(within(panel).getByTestId('session-kpi-alerts')).toHaveTextContent('2');

    const rows = within(panel).getAllByTestId('session-timeline-row');
    expect(rows).toHaveLength(3);

    // Row 1: Critical watermark + multi-point SVG sparkline + guard alert badge
    expect(rows[0]).toHaveAttribute('data-watermark', 'critical');
    expect(rows[0]).toHaveTextContent('Claude Code');
    expect(rows[0]).toHaveTextContent('claude-sonnet-4');
    expect(within(rows[0]).getByTestId('session-protocol-tag')).toHaveTextContent('anthropic');
    expect(rows[0]).toHaveTextContent('14 轮');
    expect(within(rows[0]).getByTestId('session-watermark-tag')).toHaveTextContent('爆窗预警 · 预计剩 1 轮');
    expect(rows[0]).toHaveTextContent('护栏告警 1 轮');
    expect(within(rows[0]).getByTestId('session-context-ratio')).toHaveTextContent('176K / 200K tok');
    expect(within(rows[0]).getByTestId('session-utilization-pct')).toHaveTextContent('88.0%');
    expect(within(rows[0]).getByTestId('session-utilization-meter')).toHaveAttribute('aria-valuenow', '88');
    expect(within(rows[0]).getByTestId('session-sparkline-svg')).toBeInTheDocument();
    expect(within(rows[0]).getByTestId('sparkline-orig-line')).toBeInTheDocument();
    expect(within(rows[0]).getByTestId('sparkline-sent-line')).toBeInTheDocument();
    expect(rows[0]).toHaveTextContent('缓存命中 78.6%');
    expect(rows[0]).toHaveTextContent('快模型分流 21.4%');
    expect(rows[0]).toHaveTextContent('148K tok');
    expect(rows[0]).toHaveTextContent('$0.444');

    // Row 2: Warn watermark + single-point sparkline
    expect(rows[1]).toHaveAttribute('data-watermark', 'warn');
    expect(within(rows[1]).getByTestId('session-watermark-tag')).toHaveTextContent('接近上限 · 预计剩 4 轮');
    expect(within(rows[1]).getByTestId('session-protocol-tag')).toHaveTextContent('responses');
    expect(within(rows[1]).getByTestId('session-sparkline-svg')).toBeInTheDocument();

    // Row 3: OK watermark + empty points fallback (never displays -1 turns!)
    expect(rows[2]).toHaveAttribute('data-watermark', 'ok');
    expect(within(rows[2]).getByTestId('session-watermark-tag')).toHaveTextContent('水位正常');
    expect(rows[2]).not.toHaveTextContent('-1');
    expect(within(rows[2]).getByTestId('session-sparkline-empty')).toHaveTextContent('暂无轮次曲线');
  });
});
