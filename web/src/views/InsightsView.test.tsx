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

    // Simulate 360px container width so widened tooltip stays non-wrapping and clamps inside bounds
    const chartBox = container.querySelector('.relative.w-full.overflow-hidden') as HTMLDivElement;
    expect(chartBox.className).not.toContain('border ');
    Object.defineProperty(chartBox, 'clientWidth', { configurable: true, value: 360 });

    fireEvent.focus(hitButtons[1]);
    const tip = await screen.findByTestId('savings-chart-tooltip');
    expect(tip.className).toContain('min-w-[296px]');
    expect(tip.className).toContain('max-w-[380px]');
    expect(tip.className).toContain('whitespace-nowrap');
    const leftVal = parseFloat(tip.style.left);
    expect(leftVal).toBeGreaterThanOrEqual(8);
    expect(leftVal).toBeLessThanOrEqual(60);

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

  it('supports compression ratio trend toggle, click-to-pin bucket inspector, non-wrapping 8,350 tok tooltip, and 2025-26 USD ROI display', async () => {
    const health = makeHealth();
    health.profile.consumer_input_usd_per_1m = 3;
    health.roi = {
      adopted_saved_tokens: 8350,
      compiler_calls: 4,
      compiler_input_tokens: 400,
      compiler_output_tokens: 150,
      compiler_total_tokens: 550,
      net_saved_tokens: 7800,
      upstream_prompt_tokens: 4650,
      upstream_cached_tokens: 1000,
      upstream_cache_creation_tokens: 0,
      break_even_reached: true,
      pricing_configured: true,
      compiler_cost_usd: 0.0002,
      compiler_cost_usd_exact: 0.0002,
      consumer_gross_saved_usd: 0.0251,
      upstream_cache_saved_usd: 0.0027,
      net_saved_usd: 0.0249,
      net_saved_usd_exact: 0.0249,
      combined_saved_usd: 0.0276,
      roi_multiple: 125.5,
      cost_break_even_reached: true,
      token_encoding: 'o200k_base',
      measurement_kind: 'exact',
      pricing_disclaimer: '估算费用基于 2025-26 费率配置',
    };

    const series: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700007200,
      points: [
        {
          t: 1700000000,
          proxy_orig: 10000,
          proxy_saved: 6700,
          compile_orig: 3000,
          compile_saved: 1650,
          dry_run_orig: 0,
          dry_run_saved: 0,
          events: 5,
        },
        {
          t: 1700003600,
          proxy_orig: 2000,
          proxy_saved: 1000,
          compile_orig: 0,
          compile_saved: 0,
          dry_run_orig: 0,
          dry_run_saved: 0,
          events: 1,
        },
      ],
      totals: {
        orig_tokens: 15000,
        saved_tokens: 9350,
        ratio_pct: 62.3,
        proxy_saved: 7700,
        compile_saved: 1650,
        dry_run_orig: 0,
        dry_run_saved: 0,
        events: 6,
      },
      note: '',
    };

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(series);

    const { container } = render(<InsightsView health={health} authRevision={0} />);

    // 2025-26 USD ROI display
    const roiPanel = await screen.findByTestId('insights-usd-roi');
    expect(within(roiPanel).getByText('$0.0249')).toBeInTheDocument();
    expect(within(roiPanel).getByText('$0.0276')).toBeInTheDocument();
    expect(within(roiPanel).getByText('125.50x')).toBeInTheDocument();

    // Click to pin first bucket (8,350 tok) and confirm it stays pinned on mouseLeave
    const hitButtons = await screen.findAllByRole('button', { name: /时间桶/ });
    fireEvent.click(hitButtons[0]);
    const chartBox = container.querySelector('.relative.w-full.overflow-hidden') as HTMLDivElement;
    fireEvent.mouseLeave(chartBox);

    const tip = await screen.findByTestId('savings-chart-tooltip');
    expect(tip).toHaveTextContent('实际节省 8,350 tok (代理 6,700 · 编译台 1,650)');
    expect(tip).toHaveTextContent('已固定');

    const inspector = screen.getByTestId('pinned-bucket-inspector');
    expect(inspector).toHaveTextContent('8,350');
    expect(inspector).toHaveTextContent('估算节省 $0.0250');

    // Unpin via button
    fireEvent.click(within(inspector).getByRole('button', { name: '取消固定时间桶' }));
    expect(screen.queryByTestId('pinned-bucket-inspector')).not.toBeInTheDocument();

    // Toggle Compression Ratio Trend (%)
    fireEvent.click(screen.getByRole('button', { name: '压缩率 %' }));
    expect(await screen.findByTestId('ratio-end-label-real')).toHaveTextContent('综合 62.3%');
    const svg = screen.getByRole('img', { name: '节省趋势图表' });
    expect(within(svg).getByText('100%')).toBeInTheDocument();
  });

  it('separates close ratio-end-label-real and ratio-end-label-dry by >= 18px inside plot bounds', async () => {
    const closeRatioSeries: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700007200,
      points: [
        {
          t: 1700000000,
          proxy_orig: 1000,
          proxy_saved: 400,
          compile_orig: 0,
          compile_saved: 0,
          dry_run_orig: 1000,
          dry_run_saved: 375,
          events: 2,
        },
      ],
      totals: {
        orig_tokens: 1000,
        saved_tokens: 400,
        ratio_pct: 40.0,
        proxy_saved: 400,
        compile_saved: 0,
        dry_run_orig: 1000,
        dry_run_saved: 375,
        events: 2,
      },
      note: '',
    };

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(closeRatioSeries);

    render(<InsightsView health={makeHealth()} authRevision={0} />);

    fireEvent.click(await screen.findByRole('button', { name: '压缩率 %' }));
    const realLbl = await screen.findByTestId('ratio-end-label-real');
    const dryLbl = screen.getByTestId('ratio-end-label-dry');
    expect(realLbl).toHaveTextContent('综合 40.0%');
    expect(dryLbl).toHaveTextContent('潜在 37.5%');

    const realY = Number(realLbl.getAttribute('y'));
    const dryY = Number(dryLbl.getAttribute('y'));
    expect(Math.abs(dryY - realY)).toBeGreaterThanOrEqual(18);
    expect(realY).toBeGreaterThanOrEqual(34);
    expect(realY).toBeLessThanOrEqual(274);
    expect(dryY).toBeGreaterThanOrEqual(34);
    expect(dryY).toBeLessThanOrEqual(274);
  });
});
