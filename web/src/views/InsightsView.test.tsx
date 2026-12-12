import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { BabelApiError, apiClient } from '../api/client';
import type { HealthResponse, SavingsSeries } from '../api/types';
import InsightsView from './InsightsView';

function makeHealth(): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.8.0',
    circuit: { state: 'CLOSED' },
    concurrency: { limit: 4, in_flight: 0 },
    adaptive_concurrency: {},
    proxy_speed: {
      dry_run: false,
      validation_cache_ttl: '10m',
      negative_cache_ttl: '2m',
      compile_budget: '1500ms',
      async_warmup: true,
      skip_cache_control: true,
      validation_cache_persist: false,
      compress_developer: true,
      compress_tool_results: true,
      auto_repair_literals: true,
      compress_tool_descriptions: true,
      tool_result_distill: 'off',
      warmup_user_min_hits: 2,
      min_runes: 150,
      skip_non_prose: true,
      local_fast_path: true,
      warmup_workers: 2,
      default_domains: [],
      tool_result_keep_recent: 2,
    },
    metrics: {} as HealthResponse['metrics'],
    roi: {} as HealthResponse['roi'],
    breakdown: {
      by_protocol: {
        anthropic: { requests: 12, saved_tokens: 4500 },
      },
      by_role: {
        system: { orig_tokens: 9000, saved_tokens: 4500, adopted_count: 12 },
      },
    },
    profile: {
      name: 'main',
      model: 'deepseek-chat',
      fallback_profile: '',
      disable_thinking: true,
      reasoning_effort: '',
      token_encoding: 'o200k_base',
      upstream_url: '',
      upstream_openai: '',
      upstream_anthropic: '',
      upstream_gemini: '',
      compiler_input_usd_per_1m: 0,
      compiler_output_usd_per_1m: 0,
      consumer_input_usd_per_1m: 0,
      cache_read_discount: 0,
    },
    cache: { entries: 0, bytes: 0 },
  };
}

describe('InsightsView', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('formats >=1e9 as B, enforces yMax >= 4 without duplicate ticks, clamps negative buckets, and avoids end-label overlap', async () => {
    const seriesBillions: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700007200,
      points: [
        {
          t: 1700000000,
          proxy_orig: 2_000_000_000,
          proxy_saved: 1_500_000_000,
          compile_orig: 0,
          compile_saved: -500, // negative bucket must clamp to 0
          dry_run_orig: 2_000_000_000,
          dry_run_saved: 1_500_000_000, // identical height to test non-colliding end labels
          events: 1,
        },
        {
          t: 1700003600,
          proxy_orig: 0,
          proxy_saved: 0,
          compile_orig: 0,
          compile_saved: 0,
          dry_run_orig: 0,
          dry_run_saved: 0,
          events: 0,
        },
      ],
      totals: {
        orig_tokens: 2_000_000_000,
        saved_tokens: 1_500_000_000,
        ratio_pct: 75,
        proxy_saved: 1_500_000_000,
        compile_saved: 0,
        dry_run_orig: 2_000_000_000,
        dry_run_saved: 1_500_000_000,
        events: 1,
      },
      note: '',
    };

    const getSavingsMock = vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(seriesBillions);

    render(<InsightsView health={makeHealth()} authRevision={0} />);

    // Verify 1.5B end label and B-formatted Y-axis ticks
    const realLbl = await screen.findByTestId('cum-end-label-real');
    const dryLbl = screen.getByTestId('cum-end-label-dry');
    expect(realLbl).toHaveTextContent('累计 1.5B');
    expect(dryLbl).toHaveTextContent('潜在 1.5B');
    const yReal = Number(realLbl.getAttribute('y'));
    const yDry = Number(dryLbl.getAttribute('y'));
    expect(Math.abs(yDry - yReal)).toBeGreaterThanOrEqual(16);

    const svg = screen.getByRole('img', { name: '节省趋势图表' });
    expect(within(svg).getByText('2B')).toBeInTheDocument();

    // Switch to 1h with tiny value=1 to verify yMax >= 4 (ticks 0, 1, 2, 3, 4 without duplicates)
    getSavingsMock.mockResolvedValueOnce({
      range: '1h',
      step_seconds: 60,
      start: 1700000000,
      end: 1700000120,
      points: [
        {
          t: 1700000000,
          proxy_orig: 5,
          proxy_saved: 1,
          compile_orig: 0,
          compile_saved: 0,
          dry_run_orig: 5,
          dry_run_saved: 1,
          events: 1,
        },
      ],
      totals: {
        orig_tokens: 5,
        saved_tokens: 1,
        ratio_pct: 20,
        proxy_saved: 1,
        compile_saved: 0,
        dry_run_orig: 5,
        dry_run_saved: 1,
        events: 1,
      },
      note: '',
    });

    fireEvent.click(screen.getByRole('tab', { name: '1h' }));

    await waitFor(() => {
      const updatedSvg = screen.getByRole('img', { name: '节省趋势图表' });
      expect(within(updatedSvg).getByText('4')).toBeInTheDocument();
      expect(within(updatedSvg).getByText('3')).toBeInTheDocument();
      expect(within(updatedSvg).getByText('2')).toBeInTheDocument();
      expect(within(updatedSvg).getByText('1')).toBeInTheDocument();
      expect(within(updatedSvg).getByText('0')).toBeInTheDocument();
    });

    // Cumulative end labels near baseBottom must still stay separated
    const tinyRealY = Number(screen.getByTestId('cum-end-label-real').getAttribute('y'));
    const tinyDryY = Number(screen.getByTestId('cum-end-label-dry').getAttribute('y'));
    expect(Math.abs(tinyDryY - tinyRealY)).toBeGreaterThanOrEqual(16);
  });

  it('supports keyboard-focusable chart tooltip clamped on narrow container and renders EmptyState when empty', async () => {
    const series: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700007200,
      points: [
        {
          t: 1700000000,
          proxy_orig: 1000,
          proxy_saved: 600,
          compile_orig: 0,
          compile_saved: 0,
          dry_run_orig: 0,
          dry_run_saved: 0,
          events: 1,
        },
        {
          t: 1700003600,
          proxy_orig: 2000,
          proxy_saved: 1200,
          compile_orig: 0,
          compile_saved: 0,
          dry_run_orig: 0,
          dry_run_saved: 0,
          events: 2,
        },
      ],
      totals: {
        orig_tokens: 3000,
        saved_tokens: 1800,
        ratio_pct: 60,
        proxy_saved: 1800,
        compile_saved: 0,
        dry_run_orig: 0,
        dry_run_saved: 0,
        events: 3,
      },
      note: '',
    };

    const getSavingsMock = vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(series);

    const { container } = render(<InsightsView health={makeHealth()} authRevision={0} />);

    const hitButtons = await screen.findAllByRole('button', { name: /时间桶/ });
    expect(hitButtons).toHaveLength(2);
    expect(hitButtons[1]).toHaveAttribute('tabindex', '0');

    // Clarified live session breakdown table titles
    expect(screen.getByRole('heading', { name: '当前会话实时协议分布' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: '当前会话实时角色块分布' })).toBeInTheDocument();

    // Simulate 360px container width so widened 264px tooltip clamps inside bounds
    const chartBox = container.querySelector('.relative.w-full.overflow-hidden') as HTMLDivElement;
    Object.defineProperty(chartBox, 'clientWidth', { configurable: true, value: 360 });

    fireEvent.focus(hitButtons[1]);
    const tip = await screen.findByTestId('savings-chart-tooltip');
    const leftVal = parseFloat(tip.style.left);
    expect(leftVal).toBeGreaterThanOrEqual(8);
    expect(parseFloat(tip.style.width)).toBe(264);
    expect(leftVal + 264).toBeLessThanOrEqual(360);

    // Switch to 分桶明细 mode
    fireEvent.click(screen.getByRole('button', { name: '分桶明细' }));
    expect(screen.getByText('代理实省')).toBeInTheDocument();

    // Switch to 7d with 0 buckets -> renders EmptyState
    getSavingsMock.mockResolvedValueOnce({
      range: '7d',
      step_seconds: 21600,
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
    });

    fireEvent.click(screen.getByRole('tab', { name: '7d' }));
    expect(await screen.findByText('该时间段暂无节省记录')).toBeInTheDocument();
  });

  it('handles 401 auth errors gracefully', async () => {
    vi.spyOn(apiClient, 'getSavings').mockRejectedValueOnce(
      new BabelApiError('未提供管理口令', { status: 401, authRequired: true }),
    );

    render(<InsightsView health={makeHealth()} authRevision={0} />);
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(/管理接口需要鉴权：未提供管理口令/);
  });
});
