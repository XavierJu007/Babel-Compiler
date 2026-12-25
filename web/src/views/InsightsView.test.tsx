import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { BabelApiError, apiClient } from '../api/client';
import type { HealthResponse, SavingsSeries, SessionReport, XRayReport } from '../api/types';
import { ToastProvider } from '../components/ui/ToastProvider';
import InsightsView from './InsightsView';

function makeHealth(): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.0.0',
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
      by_protocol: { anthropic: { requests: 12, saved_tokens: 4500 } },
      by_role: { system: { orig_tokens: 9000, saved_tokens: 4500, adopted_count: 12 } },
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
    vi.spyOn(apiClient, 'getSessions').mockResolvedValue({
      range: '24h',
      sessions_total: 0,
      active_sessions: 0,
      watermark_alerts: 0,
      sessions: [],
      updated_at: '2026-12-25T10:00:00Z',
    });
    vi.spyOn(apiClient, 'getXRay').mockResolvedValue({
      range: '24h',
      requests_analyzed: 0,
      total_tokens: 0,
      saved_tokens: 0,
      composition: {
        system_prompt: 0,
        tool_schemas: 0,
        file_reads: 0,
        shell_logs: 0,
        conversation: 0,
      },
      mcp_servers: [],
      file_hotspots: [],
      recommendations: [],
      updated_at: '2026-12-25T10:00:00Z',
    });
  });

  it('strictly separates 4 honest metrics (P1-01), renders cost waterfall ledger, why-not-compressed bars, and grouping selector', async () => {
    const series: SavingsSeries = {
      range: '7d',
      step_seconds: 21600,
      start: 1700000000,
      end: 1700043200,
      points: [
        {
          t: 1700000000,
          proxy_orig: 100000,
          proxy_total_orig: 100000,
          proxy_saved: 5000,
          compile_orig: 10000,
          compile_saved: 4000, // MUST stay separated from actual proxy savings!
          dry_run_orig: 20000,
          dry_run_saved: 4800,
          events: 3,
          net_saved_usd: 7.54,
        },
      ],
      totals: {
        orig_tokens: 100000,
        saved_tokens: 5000,
        ratio_pct: 5.0,
        proxy_orig: 100000,
        proxy_adopted_orig: 10000,
        proxy_saved: 5000,
        hit_only_ratio_pct: 50.0,
        compile_orig: 10000,
        compile_saved: 4000,
        dry_run_orig: 20000,
        dry_run_saved: 4800,
        events: 3,
      },
      note: '',
      proxy_actual: {
        requests: 3,
        adopted_requests: 1,
        passthrough_requests: 2,
        total_orig_tokens: 100000,
        total_sent_tokens: 95000,
        adopted_orig_tokens: 10000,
        saved_tokens: 5000,
        full_traffic_savings_rate_pct: 5.0,
        hit_only_compression_rate_pct: 50.0,
        passthrough_ratio_pct: 66.7,
      },
      compiler_workbench: {
        events: 2,
        orig_tokens: 10000,
        compiled_tokens: 6000,
        reduced_tokens: 4000,
        avg_reduction_pct: 40.0,
      },
      dry_run_potential: {
        requests: 4,
        would_adopt_requests: 2,
        orig_tokens: 20000,
        potential_saved_tokens: 4800,
        potential_savings_rate_pct: 24.0,
        estimated_compiler_cost_usd: 0.13,
      },
      net_savings: {
        original_estimated_cost_usd: 28.4,
        proxy_gross_saved_usd: 8.62,
        compiler_cost_usd: 0.72,
        validator_cost_usd: 0.36,
        net_saved_usd: 7.54,
        net_cost_reduction_pct: 26.5,
        compiler_cost_ratio_pct: 12.5,
        upstream_cache_saved_usd: 1.8,
        metering_precision: 'exact',
        pricing_snapshot_applied: true,
        pricing_configured: true,
        currency: 'USD',
      },
      why_not_compressed: [
        { code: 'too_short', label: '短文本', count: 42, share_pct: 42, orig_tokens: 3400 },
        { code: 'first_seen_warmup', label: '首次出现', count: 28, share_pct: 28, orig_tokens: 18000 },
        { code: 'upstream_cache_prefix_guard', label: '上游缓存前缀保护', count: 17, share_pct: 17, orig_tokens: 24000 },
      ],
      breakdowns: {
        by_client: [
          {
            key: 'Claude Code',
            requests: 10,
            adopted_requests: 7,
            orig_tokens: 80000,
            saved_tokens: 24000,
            savings_rate_pct: 30.0,
            net_saved_usd: 5.1,
          },
        ],
        by_upstream_model: [
          {
            key: 'claude-sonnet-4',
            requests: 10,
            adopted_requests: 7,
            orig_tokens: 80000,
            saved_tokens: 24000,
            savings_rate_pct: 30.0,
            gross_saved_usd: 5.5,
            compiler_cost_usd: 0.3,
            validator_cost_usd: 0.1,
            net_saved_usd: 5.1,
          },
        ],
        by_strategy: [{ key: 'balanced', requests: 10, orig_tokens: 80000, saved_tokens: 24000, savings_rate_pct: 30.0 }],
        by_compression_source: {
          local: { requests: 4, orig_tokens: 20000, saved_tokens: 4000 },
          llm: { requests: 3, orig_tokens: 40000, saved_tokens: 20000 },
          passthrough: { requests: 3, orig_tokens: 20000, saved_tokens: 0 },
        },
        by_cache_status: {
          cache_hit: { requests: 5, orig_tokens: 45000, saved_tokens: 18000 },
          recompiled: { requests: 2, orig_tokens: 15000, saved_tokens: 6000 },
        },
        by_metering: { exact_requests: 8, estimated_requests: 2 },
      },
    };

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(series);

    render(<InsightsView health={makeHealth()} authRevision={0} />);

    // 4 strictly separated metrics
    const grid = await screen.findByTestId('honest-metrics-grid');
    expect(within(grid).getByText('实际代理节省')).toBeInTheDocument();
    expect(within(grid).getByText('5,000')).toBeInTheDocument();
    expect(within(grid).getByText('5.0%')).toBeInTheDocument(); // full-traffic rate
    expect(within(grid).getByText('50.0%')).toBeInTheDocument(); // hit-only rate
    expect(within(grid).getByText('编译台文本缩减')).toBeInTheDocument();
    expect(within(grid).getByText('4,000')).toBeInTheDocument();
    expect(within(grid).getByText('Dry-Run 潜在节省')).toBeInTheDocument();
    expect(within(grid).getByText('4,800')).toBeInTheDocument();
    expect(within(grid).getByText('精确计量')).toBeInTheDocument();
    expect(within(grid).getByText('请求时刻快照')).toBeInTheDocument();

    // Cost waterfall ledger + attribution guardrail
    const ledger = screen.getByTestId('cost-waterfall-ledger');
    expect(within(ledger).getByText('$28.4000')).toBeInTheDocument();
    expect(within(ledger).getByText('-$8.6200')).toBeInTheDocument();
    expect(within(ledger).getByText('+$0.7200')).toBeInTheDocument();
    expect(within(ledger).getByText('+$0.3600')).toBeInTheDocument();
    expect(within(ledger).getByText('$7.5400')).toBeInTheDocument();
    expect(within(ledger).getByText('26.5%')).toBeInTheDocument();
    expect(within(ledger).getByText(/不把上游原本就会发生的 Prompt Cache 折扣错误归因于 Babel/)).toBeInTheDocument();

    // Why Not Compressed panel
    const whyPanel = screen.getByTestId('why-not-compressed-panel');
    expect(within(whyPanel).getByText('短文本')).toBeInTheDocument();
    expect(within(whyPanel).getByText('42%')).toBeInTheDocument();
    expect(within(whyPanel).getByText('首次出现')).toBeInTheDocument();
    expect(within(whyPanel).getByText('上游缓存前缀保护')).toBeInTheDocument();

    // Multi-dimensional breakdown grouping switcher
    const breakdown = screen.getByTestId('savings-breakdown-panel');
    expect(within(breakdown).getByText('Claude Code')).toBeInTheDocument();
    fireEvent.click(within(breakdown).getByRole('button', { name: '按上游模型' }));
    expect(within(breakdown).getByText('claude-sonnet-4')).toBeInTheDocument();
    fireEvent.click(within(breakdown).getByRole('button', { name: '本地 vs LLM' }));
    expect(within(breakdown).getByText('本地确定性压缩')).toBeInTheDocument();
    fireEvent.click(within(breakdown).getByRole('button', { name: '缓存命中 vs 重编译' }));
    expect(within(breakdown).getByText(/缓存命中复用/)).toBeInTheDocument();
    fireEvent.click(within(breakdown).getByRole('button', { name: '协议与角色' }));
    expect(within(breakdown).getByRole('heading', { name: '当前会话实时协议分布' })).toBeInTheDocument();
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
          compile_saved: -500,
          dry_run_orig: 2_000_000_000,
          dry_run_saved: 1_500_000_000,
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

    const realLbl = await screen.findByTestId('cum-end-label-real');
    const dryLbl = screen.getByTestId('cum-end-label-dry');
    expect(realLbl).toHaveTextContent('累计 1.5B');
    expect(dryLbl).toHaveTextContent('潜在 1.5B');
    expect(Math.abs(Number(dryLbl.getAttribute('y')) - Number(realLbl.getAttribute('y')))).toBeGreaterThanOrEqual(16);

    const svg = screen.getByRole('img', { name: '节省趋势图表' });
    expect(within(svg).getByText('2B')).toBeInTheDocument();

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
      expect(within(updatedSvg).getByText('0')).toBeInTheDocument();
    });
  });

  it('supports click-to-pin bucket inspector, ratio mode separation, and 401 auth handling', async () => {
    const closeRatioSeries: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700007200,
      points: [
        {
          t: 1700000000,
          proxy_orig: 10000,
          proxy_saved: 4000,
          compile_orig: 3000,
          compile_saved: 1500,
          dry_run_orig: 10000,
          dry_run_saved: 3750,
          events: 2,
        },
      ],
      totals: {
        orig_tokens: 10000,
        saved_tokens: 4000,
        ratio_pct: 40.0,
        proxy_saved: 4000,
        compile_saved: 1500,
        dry_run_orig: 10000,
        dry_run_saved: 3750,
        events: 2,
      },
      note: '',
    };

    const getSavingsMock = vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(closeRatioSeries);

    render(<InsightsView health={makeHealth()} authRevision={0} />);

    // Click to pin bucket — tooltip keeps proxy actual (4,000) distinct from compile workbench (1,500)
    const hitButtons = await screen.findAllByRole('button', { name: /时间桶/ });
    fireEvent.click(hitButtons[0]);
    const tip = await screen.findByTestId('savings-chart-tooltip');
    expect(tip).toHaveTextContent('实际代理节省 4,000 tok');
    expect(tip).toHaveTextContent('编译台文本缩减 1,500 tok（独立统计）');

    const inspector = screen.getByTestId('pinned-bucket-inspector');
    expect(inspector).toHaveTextContent('代理实省 4,000 tok');
    fireEvent.click(within(inspector).getByRole('button', { name: '取消固定时间桶' }));
    expect(screen.queryByTestId('pinned-bucket-inspector')).not.toBeInTheDocument();

    // Ratio mode end labels stay separated
    fireEvent.click(screen.getByRole('button', { name: '压缩率 %' }));
    const realLbl = await screen.findByTestId('ratio-end-label-real');
    const dryLbl = screen.getByTestId('ratio-end-label-dry');
    expect(realLbl).toHaveTextContent('全量 40.0%');
    expect(dryLbl).toHaveTextContent('潜在 37.5%');
    expect(Math.abs(Number(dryLbl.getAttribute('y')) - Number(realLbl.getAttribute('y')))).toBeGreaterThanOrEqual(18);

    // 401 auth error
    getSavingsMock.mockRejectedValueOnce(new BabelApiError('未提供管理口令', { status: 401, authRequired: true }));
    fireEvent.click(screen.getByRole('tab', { name: '1h' }));
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(/管理接口需要鉴权：未提供管理口令/);
  });

  it('synchronizes ContextXRayPanel with active 1h/24h/7d range tabs and handles unavailable endpoint gracefully', async () => {
    const emptySeries: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700003600,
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
    };
    const xray24h: XRayReport = {
      range: '24h',
      requests_analyzed: 18,
      total_tokens: 60000,
      saved_tokens: 15000,
      composition: {
        system_prompt: 10000,
        tool_schemas: 24000,
        file_reads: 12000,
        shell_logs: 6000,
        conversation: 8000,
      },
      mcp_servers: [
        {
          server: 'jira-mcp',
          defined_tools: 16,
          called_tools: 0,
          unused_tools: 16,
          call_count: 0,
          avg_tokens_per_turn: 2100,
          total_tokens: 21000,
          wasted_tokens: 21000,
          is_zombie: true,
        },
      ],
      file_hotspots: [],
      recommendations: [],
      updated_at: '2026-12-25T10:00:00Z',
    };
    const xray7d: XRayReport = {
      ...xray24h,
      range: '7d',
      requests_analyzed: 120,
      total_tokens: 420000,
      saved_tokens: 140000,
    };

    vi.spyOn(apiClient, 'getSavings').mockResolvedValue(emptySeries);
    const getXRaySpy = vi
      .spyOn(apiClient, 'getXRay')
      .mockResolvedValueOnce(xray24h)
      .mockResolvedValueOnce(xray7d);

    render(<InsightsView health={makeHealth()} authRevision={0} />);

    const xrayPanel = await screen.findByTestId('context-xray-panel');
    await waitFor(() => {
      expect(getXRaySpy).toHaveBeenCalledWith('24h', expect.any(AbortSignal));
      expect(xrayPanel).toHaveTextContent('已分析 18 次请求');
      expect(xrayPanel).toHaveTextContent('jira-mcp');
    });

    fireEvent.click(screen.getByRole('tab', { name: '7d' }));
    await waitFor(() => {
      expect(getXRaySpy).toHaveBeenCalledWith('7d', expect.any(AbortSignal));
      expect(xrayPanel).toHaveTextContent('已分析 120 次请求');
      expect(xrayPanel).toHaveTextContent('(近 7 天)');
    });
  });

  it('synchronizes SessionTimelinePanel across range tabs and exports redacted Markdown report with toast feedback', async () => {
    const emptySeries: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700003600,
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
    };

    const sessions24h: SessionReport = {
      range: '24h',
      sessions_total: 1,
      active_sessions: 1,
      watermark_alerts: 1,
      updated_at: '2026-12-25T11:00:00Z',
      sessions: [
        {
          session_id: 'abc123def456',
          client_name: 'Claude Code',
          protocol: 'anthropic',
          model: 'claude-sonnet-4',
          context_window_tokens: 200000,
          started_at: '2026-12-25T10:30:00Z',
          last_seen_at: '2026-12-25T11:00:00Z',
          turns: 6,
          latest_context_tokens: 150000,
          peak_context_tokens: 150000,
          window_utilization_pct: 75,
          avg_tokens_per_turn: 25000,
          estimated_turns_remaining: 2,
          watermark_level: 'warn',
          cache_hit_turns: 4,
          cache_hit_rate_pct: 66.7,
          fast_tier_turns: 1,
          fast_tier_rate_pct: 16.7,
          guard_alert_turns: 0,
          total_original_tokens: 180000,
          total_saved_tokens: 30000,
          savings_rate_pct: 16.7,
          net_saved_usd: 0.09,
          points: [
            {
              turn: 1,
              timestamp: '2026-12-25T10:30:00Z',
              orig_tokens: 50000,
              sent_tokens: 40000,
              saved_tokens: 10000,
              cached_tokens: 0,
              fast_tier: false,
              guard_alert: false,
              outcome: 'adopted',
            },
            {
              turn: 2,
              timestamp: '2026-12-25T11:00:00Z',
              orig_tokens: 180000,
              sent_tokens: 150000,
              saved_tokens: 30000,
              cached_tokens: 90000,
              fast_tier: false,
              guard_alert: false,
              outcome: 'adopted',
            },
          ],
        },
      ],
    };

    const sessions7d: SessionReport = {
      ...sessions24h,
      range: '7d',
      sessions_total: 4,
      active_sessions: 2,
      watermark_alerts: 1,
    };

    vi.spyOn(apiClient, 'getSavings').mockResolvedValue(emptySeries);
    const getSessionsSpy = vi
      .spyOn(apiClient, 'getSessions')
      .mockResolvedValueOnce(sessions24h)
      .mockResolvedValueOnce(sessions7d);
    const getReportMdSpy = vi
      .spyOn(apiClient, 'getReportMarkdown')
      .mockResolvedValueOnce('# Babel Savings Report (7d)\n\nRedacted summary.\n');

    const origCreateObjectURL = URL.createObjectURL;
    const origRevokeObjectURL = URL.revokeObjectURL;
    const createUrlMock = vi.fn(() => 'blob:babel-md-test');
    const revokeUrlMock = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { value: createUrlMock, configurable: true });
    Object.defineProperty(URL, 'revokeObjectURL', { value: revokeUrlMock, configurable: true });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});

    try {
      render(
        <ToastProvider>
          <InsightsView health={makeHealth()} authRevision={0} />
        </ToastProvider>,
      );

      const sessionPanel = await screen.findByTestId('session-timeline-panel');
      await waitFor(() => {
        expect(getSessionsSpy).toHaveBeenCalledWith('24h', expect.any(AbortSignal));
        expect(sessionPanel).toHaveTextContent('Claude Code');
        expect(sessionPanel).toHaveTextContent('接近上限 · 预计剩 2 轮');
      });

      fireEvent.click(screen.getByRole('tab', { name: '7d' }));
      await waitFor(() => {
        expect(getSessionsSpy).toHaveBeenCalledWith('7d', expect.any(AbortSignal));
        expect(within(sessionPanel).getByTestId('session-kpi-total')).toHaveTextContent('4');
        expect(sessionPanel).toHaveTextContent('(近 7 天)');
      });

      fireEvent.click(screen.getByRole('button', { name: '导出脱敏周报 MD' }));
      await waitFor(() => {
        expect(getReportMdSpy).toHaveBeenCalledWith('7d');
        expect(createUrlMock).toHaveBeenCalledTimes(1);
        expect(clickSpy).toHaveBeenCalledTimes(1);
        expect(screen.getByText('已导出脱敏周报 MD (近 7 天)')).toBeInTheDocument();
        expect(screen.getByText('babel-savings-report-7d.md')).toBeInTheDocument();
      });
    } finally {
      Object.defineProperty(URL, 'createObjectURL', { value: origCreateObjectURL, configurable: true });
      Object.defineProperty(URL, 'revokeObjectURL', { value: origRevokeObjectURL, configurable: true });
    }
  });
});
