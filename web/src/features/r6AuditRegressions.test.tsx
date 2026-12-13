import { fireEvent, render, screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, clearBabelAuthToken } from '../api/client';
import type { HealthResponse, ProxyLogsResponse, SavingsSeries } from '../api/types';
import { ToastProvider } from '../components/ui/ToastProvider';
import InsightsPage from './insights/InsightsPage';
import ProxyPage from './proxy/ProxyPage';

function makeR6Health(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.4.0',
    instance_id: 'babel-r6-inst-A',
    snapshot_seq: 12,
    server_time_unix: 1700000100,
    compiler_status: 'ready',
    proxy_mode: 'active',
    policy_mode: 'active',
    experiment_state: 'idle',
    strategy_preset: 'balanced',
    configured_preset: 'balanced',
    policy_revision: 6,
    circuit: { state: 'CLOSED', failures: 0, threshold: 3 },
    concurrency: { limit: 4, in_flight: 0 },
    adaptive_concurrency: {},
    proxy_speed: {
      dry_run: false,
      proxy_mode: 'active',
      experiment_state: 'idle',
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
      tool_result_distill: 'epoch',
      warmup_user_min_hits: 2,
      min_runes: 150,
      skip_non_prose: true,
      local_fast_path: true,
      warmup_workers: 2,
      default_domains: [],
      tool_result_keep_recent: 2,
    },
    metrics: {
      requests_total: 10,
      adopted_total: 6,
      adopted_orig_tokens_total: 10000,
      adopted_saved_tokens_total: 3500,
      fast_path_hit_total: 2,
      passthrough_total: 4,
      bypass_total: 0,
      dry_run_total: 0,
      dry_run_would_adopt_total: 0,
      dry_run_orig_tokens_total: 0,
      dry_run_potential_saved_tokens_total: 0,
      validation_rejected_total: 0,
      oversize_total: 0,
      budget_timeout_total: 0,
      upstream_error_total: 0,
      redact_async_total: 0,
      redact_sync_fallback_total: 0,
      redact_matched_total: 0,
      compile_samples_total: 4,
      compile_under_2s_total: 4,
      compile_over_2s_total: 0,
      compile_ms_window_count: 4,
      compile_ms_p50: 120,
      compile_ms_p95: 200,
      compile_ms_max: 220,
      local_fast_total: 2,
      cache_hit_total: 4,
      cache_miss_total: 2,
      cache_prefix_protected_total: 0,
      chunk_cache_hit_total: 0,
      upstream_prompt_tokens_total: 6500,
      upstream_cached_tokens_total: 0,
      upstream_cache_creation_tokens_total: 0,
      compiler_calls_total: 3,
      compiler_prompt_tokens_total: 50000,
      compiler_completion_tokens_total: 1200,
      tool_result_compacted_total: 0,
      compiler_failover_total: 0,
      compiler_rate_limit_total: 0,
      warmup_shed_total: 0,
      chunk_singleflight_saved_total: 0,
      literal_repair_attempt_total: 0,
      literal_repair_success_total: 0,
      tool_result_distilled_total: 0,
    },
    roi: {
      scope: 'session',
      requests: 10,
      received_requests: 10,
      completed_requests: 10,
      successful_requests: 10,
      metered_requests: 10,
      adopted_requests: 6,
      passthrough_requests: 4,
      dry_run_requests: 0,
      failed_requests: 0,
      adopted_saved_tokens: 3500,
      compiler_calls: 3,
      compiler_input_tokens: 50000,
      compiler_output_tokens: 1200,
      compiler_total_tokens: 51200,
      net_saved_tokens: -47700,
      upstream_prompt_tokens: 6500,
      upstream_cached_tokens: 0,
      upstream_cache_creation_tokens: 0,
      break_even_reached: false,
      pricing_configured: true,
      consumer_pricing_configured: true,
      compiler_pricing_configured: true,
      operating_cost_complete: true,
      unknown_operating_cost_calls: 0,
      compiler_cost_usd: 0.01,
      compiler_cost_usd_exact: 0.01,
      consumer_gross_saved_usd: 0.2,
      upstream_cache_saved_usd: 0,
      net_saved_usd: 0.19,
      net_saved_usd_exact: 0.19,
      combined_saved_usd: 0.19,
      roi_multiple: 20,
      cost_break_even_reached: true,
      token_encoding: 'o200k_base',
      measurement_kind: 'exact',
      pricing_disclaimer: '',
      proxy_full_orig_tokens: 10000,
      proxy_full_sent_tokens: 6500,
      full_traffic_savings_rate_pct: 35.0,
      hit_only_compression_rate_pct: 40.0,
    },
    breakdown: { by_role: {}, by_protocol: { anthropic: { requests: 10, saved_tokens: 3500 } } },
    profile: {
      name: 'main',
      model: 'deepseek-chat',
      fallback_profile: '',
      disable_thinking: true,
      reasoning_effort: '',
      token_encoding: 'o200k_base',
      upstream_url: '',
      upstream_openai: 'https://api.openai.com/v1',
      upstream_anthropic: 'https://api.anthropic.com',
      upstream_gemini: '',
      compiler_input_usd_per_1m: 0,
      compiler_output_usd_per_1m: 0,
      consumer_input_usd_per_1m: 3,
      cache_read_discount: 0.9,
    },
    cache: { entries: 4, bytes: 1024 },
    ...overrides,
  };
}

function makeR6LogsResponse(h: HealthResponse): ProxyLogsResponse {
  return {
    instance_id: h.instance_id,
    snapshot_seq: h.snapshot_seq,
    server_time_unix: h.server_time_unix,
    compiler_status: h.compiler_status,
    proxy_mode: h.proxy_mode,
    policy_mode: h.policy_mode,
    experiment_state: h.experiment_state,
    strategy_preset: h.strategy_preset,
    configured_preset: h.configured_preset,
    effective_policy: h.proxy_speed,
    policy_revision: h.policy_revision,
    redact_enabled: true,
    circuit: h.circuit,
    concurrency: h.concurrency,
    adaptive_concurrency: h.adaptive_concurrency,
    proxy_speed: h.proxy_speed,
    metrics: h.metrics,
    roi: h.roi,
    session_roi: h.session_roi ?? h.roi,
    ledger_roi: h.ledger_roi,
    breakdown: h.breakdown,
    storage: {
      entries: 0,
      max_entries: 500,
      unique_bytes: 0,
      logical_bytes: 0,
      dedup_saved_bytes: 0,
      max_bytes: 1024,
      evicted_bodies: 0,
    },
    setup: {
      upstream_openai: h.profile.upstream_openai,
      upstream_anthropic: h.profile.upstream_anthropic,
      upstream_gemini: h.profile.upstream_gemini,
      upstream_url: '',
      compiler_url: 'https://api.deepseek.com/chat/completions',
      fallback_profile: '',
    },
    logs: [],
    pagination: {
      page: 1,
      page_size: 20,
      total_logs: 0,
      filtered_total: 0,
      total_pages: 1,
    },
  };
}

function makeR6SavingsSeries(overrides: Partial<SavingsSeries> = {}): SavingsSeries {
  return {
    range: '24h',
    step_seconds: 3600,
    start: 1700000000,
    end: 1700086400,
    points: [
      {
        t: 1700000000,
        proxy_orig: 10000,
        proxy_saved: 2000,
        compile_orig: 0,
        compile_saved: 0,
        dry_run_orig: 0,
        dry_run_saved: 0,
        events: 10,
      },
    ],
    totals: {
      orig_tokens: 10000,
      saved_tokens: 2000,
      ratio_pct: 20,
      proxy_orig: 10000,
      proxy_saved: 2000,
      compile_saved: 0,
      dry_run_orig: 0,
      dry_run_saved: 0,
      events: 10,
    },
    note: '',
    proxy_actual: {
      requests: 10,
      adopted_requests: 6,
      passthrough_requests: 4,
      total_orig_tokens: 10000,
      total_sent_tokens: 9200, // differs from counterfactual 8,000 so separate sent summary renders
      adopted_orig_tokens: 6000,
      saved_tokens: 2000,
      full_traffic_savings_rate_pct: 20.0,
      hit_only_compression_rate_pct: 33.3,
      passthrough_ratio_pct: 40.0,
    },
    ...overrides,
  };
}

describe('Round 6 Frontend Closure Regressions (R6-P2-01, R6-P2-02)', () => {
  beforeEach(() => {
    localStorage.clear();
    clearBabelAuthToken();
    vi.restoreAllMocks();
  });

  it('R6-P2-02: derives total_sent_tokens provenance strictly from sent-dimension counts across pure-provider compressed, mixed, and local-only windows', async () => {
    // 1. Compressed requests: original is tokenizer-estimated (estimated_requests=10, exact_requests=0),
    //    but sent is 100% provider-reported (sent_provider_requests=10, sent_estimated_requests=0)
    //    -> MUST show 上游实报计费口径 while keeping original/savings quality separate!
    const compressedProviderSentSeries = makeR6SavingsSeries({
      net_savings: {
        original_estimated_cost_usd: 0.03,
        proxy_gross_saved_usd: 0.006,
        compiler_cost_usd: 0.001,
        validator_cost_usd: 0,
        net_saved_usd: 0.005,
        net_cost_reduction_pct: 16.7,
        compiler_cost_ratio_pct: 16.7,
        upstream_cache_saved_usd: 0,
        metering_precision: 'mixed',
        metering_quality: {
          original: 'tokenizer',
          sent: 'provider',
          savings: 'estimated',
          pricing: 'model_snapshot',
        },
        pricing_snapshot_applied: true,
        pricing_configured: true,
        operating_cost_complete: true,
        unknown_operating_cost_calls: 0,
        currency: 'USD',
      },
      breakdowns: {
        by_metering: {
          exact_requests: 0,
          estimated_requests: 10,
          sent_provider_requests: 10,
          sent_estimated_requests: 0,
        },
      },
    });

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(compressedProviderSentSeries);
    const providerRender = render(<InsightsPage health={makeR6Health()} authRevision={0} />);

    const providerEl = await screen.findByTestId('insights-provider-sent-tokens');
    expect(providerEl).toHaveAttribute('data-sent-source', 'provider');
    expect(providerEl).toHaveTextContent('上游实报发送：9,200 tokens');
    expect(providerEl).toHaveTextContent('上游实报计费口径');

    // Original counterfactual & savings quality remain independently disclosed
    const metricsGrid = screen.getByTestId('honest-metrics-grid');
    expect(within(metricsGrid).getByText('混合计量')).toBeInTheDocument();
    expect(within(metricsGrid).getByText('Tokenizer 分词 → 上游实报')).toBeInTheDocument();
    providerRender.unmount();

    // 2. Mixed sent sources: sent_provider_requests > 0 && sent_estimated_requests > 0
    //    -> MUST show 实发 Token（含本地估算）
    const mixedSentSeries = makeR6SavingsSeries({
      net_savings: {
        original_estimated_cost_usd: 0.03,
        proxy_gross_saved_usd: 0.006,
        compiler_cost_usd: 0.001,
        validator_cost_usd: 0,
        net_saved_usd: 0.005,
        net_cost_reduction_pct: 16.7,
        compiler_cost_ratio_pct: 16.7,
        upstream_cache_saved_usd: 0,
        metering_precision: 'mixed',
        metering_quality: {
          original: 'tokenizer',
          sent: 'tokenizer',
          savings: 'estimated',
          pricing: 'model_snapshot',
        },
        pricing_snapshot_applied: true,
        pricing_configured: true,
        operating_cost_complete: true,
        unknown_operating_cost_calls: 0,
        currency: 'USD',
      },
      breakdowns: {
        by_metering: {
          exact_requests: 4,
          estimated_requests: 6,
          sent_provider_requests: 7,
          sent_estimated_requests: 3,
        },
      },
    });

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(mixedSentSeries);
    const mixedRender = render(<InsightsPage health={makeR6Health()} authRevision={0} />);

    const mixedEl = await screen.findByTestId('insights-provider-sent-tokens');
    expect(mixedEl).toHaveAttribute('data-sent-source', 'mixed');
    expect(mixedEl).toHaveTextContent('实发 Token（含本地估算）：9,200 tokens');
    expect(mixedEl).not.toHaveTextContent('上游实报计费口径');
    mixedRender.unmount();

    // 3. Zero provider sent sources: sent_provider_requests === 0 (even when tokenizer sets metering_precision='mixed')
    //    -> MUST show 实发 Token（本地估算）
    const localOnlySentSeries = makeR6SavingsSeries({
      net_savings: {
        original_estimated_cost_usd: 0.03,
        proxy_gross_saved_usd: 0.006,
        compiler_cost_usd: 0.001,
        validator_cost_usd: 0,
        net_saved_usd: 0.005,
        net_cost_reduction_pct: 16.7,
        compiler_cost_ratio_pct: 16.7,
        upstream_cache_saved_usd: 0,
        metering_precision: 'mixed',
        metering_quality: {
          original: 'tokenizer',
          sent: 'tokenizer',
          savings: 'estimated',
          pricing: 'profile_estimate',
        },
        pricing_snapshot_applied: false,
        pricing_configured: true,
        operating_cost_complete: true,
        unknown_operating_cost_calls: 0,
        currency: 'USD',
      },
      breakdowns: {
        by_metering: {
          exact_requests: 0,
          estimated_requests: 10,
          sent_provider_requests: 0,
          sent_estimated_requests: 10,
        },
      },
    });

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(localOnlySentSeries);
    render(<InsightsPage health={makeR6Health()} authRevision={0} />);

    const localEl = await screen.findByTestId('insights-provider-sent-tokens');
    expect(localEl).toHaveAttribute('data-sent-source', 'estimated');
    expect(localEl).toHaveTextContent('实发 Token（本地估算）：9,200 tokens');
    expect(localEl).not.toHaveTextContent('含本地估算');
    expect(localEl).not.toHaveTextContent('上游实报');
  });

  it('R6-P2-01 (Insights): surfaces incomplete operating cost upper-bound caveat when operating_cost_complete=false and hides it when true', async () => {
    const incompleteHealth = makeR6Health({
      session_roi: {
        ...makeR6Health().roi,
        pricing_configured: true,
        consumer_pricing_configured: true,
        compiler_pricing_configured: false,
        operating_cost_complete: false,
        unknown_operating_cost_calls: 3,
        compiler_cost_usd: 0,
        consumer_gross_saved_usd: 0.2,
        net_saved_usd: 0.2,
        roi_multiple: null,
        cost_break_even_reached: false,
      },
    });

    const incompleteSeries = makeR6SavingsSeries({
      net_savings: {
        original_estimated_cost_usd: 0.6,
        proxy_gross_saved_usd: 0.2,
        compiler_cost_usd: 0,
        validator_cost_usd: 0,
        total_operating_cost_usd: 0,
        cost_breakdown: {
          sync_compile_usd: 0,
          async_warmup_usd: 0,
          fallback_compile_usd: 0,
          validator_usd: 0,
          reader_usd: 0,
          manual_workbench_usd: 0,
          dry_run_usd: 0,
        },
        net_saved_usd: 0.2,
        net_cost_reduction_pct: 33.3,
        compiler_cost_ratio_pct: 0,
        upstream_cache_saved_usd: 0,
        metering_precision: 'exact',
        metering_quality: {
          original: 'provider',
          sent: 'provider',
          savings: 'derived',
          pricing: 'partial_unknown',
        },
        pricing_basis: 'partial_unknown',
        pricing_snapshot_applied: true,
        pricing_configured: true,
        consumer_pricing_configured: true,
        compiler_pricing_configured: false,
        operating_cost_complete: false,
        unknown_operating_cost_calls: 3,
        currency: 'USD',
      },
      breakdowns: {
        by_metering: {
          exact_requests: 10,
          estimated_requests: 0,
          sent_provider_requests: 10,
          sent_estimated_requests: 0,
        },
      },
    });

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(incompleteSeries);
    const incompleteRender = render(
      <InsightsPage health={incompleteHealth} authRevision={0} onNavigate={() => {}} />,
    );

    const grid = await screen.findByTestId('honest-metrics-grid');
    const gridWarning = within(grid).getByTestId('honest-net-incomplete-warning');
    expect(gridWarning).toHaveTextContent('上限估算 · 运营成本不完整');
    expect(gridWarning).toHaveTextContent('净节省（不含 3 次未定价编译调用）');
    expect(within(grid).getByText('部分费率缺失')).toBeInTheDocument();

    const ledger = screen.getByTestId('cost-waterfall-ledger');
    expect(within(ledger).getByTestId('ledger-incomplete-operating-cost-badge')).toHaveTextContent(
      '上限估算 · 不含 3 次未定价编译调用',
    );
    expect(within(ledger).getByTestId('ledger-incomplete-operating-cost-warning')).toHaveTextContent(
      '3 次未定价编译/校验调用',
    );
    expect(within(ledger).getByText('净节省（不含 3 次未定价编译调用）')).toBeInTheDocument();
    expect(within(ledger).getByText('运营成本未完整定价')).toBeInTheDocument();
    expect(within(ledger).getByRole('button', { name: '配置模型单价' })).toBeInTheDocument();

    const breakdown = screen.getByTestId('savings-breakdown-panel');
    expect(within(breakdown).getByTestId('breakdown-incomplete-operating-cost-badge')).toHaveTextContent(
      '净节省上限 · 不含 3 次未定价调用',
    );

    incompleteRender.unmount();

    // Now verify all incomplete operating-cost warnings stay hidden when operating_cost_complete=true
    const completeSeries = makeR6SavingsSeries({
      net_savings: {
        original_estimated_cost_usd: 0.6,
        proxy_gross_saved_usd: 0.2,
        compiler_cost_usd: 0.01,
        validator_cost_usd: 0,
        total_operating_cost_usd: 0.01,
        net_saved_usd: 0.19,
        net_cost_reduction_pct: 31.7,
        compiler_cost_ratio_pct: 5.0,
        upstream_cache_saved_usd: 0,
        metering_precision: 'exact',
        metering_quality: {
          original: 'provider',
          sent: 'provider',
          savings: 'derived',
          pricing: 'model_snapshot',
        },
        pricing_basis: 'model_snapshot',
        pricing_snapshot_applied: true,
        pricing_configured: true,
        consumer_pricing_configured: true,
        compiler_pricing_configured: true,
        operating_cost_complete: true,
        unknown_operating_cost_calls: 0,
        currency: 'USD',
      },
    });

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(completeSeries);
    render(<InsightsPage health={makeR6Health()} authRevision={0} onNavigate={() => {}} />);

    const completeLedger = await screen.findByTestId('cost-waterfall-ledger');
    expect(screen.queryByTestId('honest-net-incomplete-warning')).not.toBeInTheDocument();
    expect(screen.queryByTestId('ledger-incomplete-operating-cost-badge')).not.toBeInTheDocument();
    expect(screen.queryByTestId('ledger-incomplete-operating-cost-warning')).not.toBeInTheDocument();
    expect(screen.queryByTestId('breakdown-incomplete-operating-cost-badge')).not.toBeInTheDocument();
    expect(within(completeLedger).getByText('净节省')).toBeInTheDocument();
    expect(within(completeLedger).getByText('已达成本正收益')).toBeInTheDocument();
  });

  it('R6-P2-01 (Proxy KPI): flags partial/upper-bound net USD per active scope when operating_cost_complete=false and hides warning when true', async () => {
    const base = makeR6Health();
    const health = makeR6Health({
      session_roi: {
        ...base.roi,
        scope: 'session',
        pricing_configured: true,
        consumer_pricing_configured: true,
        compiler_pricing_configured: false,
        operating_cost_complete: false,
        unknown_operating_cost_calls: 4,
        compiler_cost_usd: 0,
        consumer_gross_saved_usd: 0.2,
        net_saved_usd: 0.2,
        roi_multiple: null,
        cost_break_even_reached: false,
      },
      ledger_roi: {
        ...base.roi,
        scope: 'ledger',
        pricing_configured: true,
        consumer_pricing_configured: true,
        compiler_pricing_configured: true,
        operating_cost_complete: true,
        unknown_operating_cost_calls: 0,
        compiler_cost_usd: 0.05,
        consumer_gross_saved_usd: 1.55,
        net_saved_usd: 1.5,
        roi_multiple: 31,
        cost_break_even_reached: true,
      },
    });

    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeR6LogsResponse(health));

    render(
      <ToastProvider>
        <ProxyPage health={health} authRevision={0} />
      </ToastProvider>,
    );

    // Session scope: operating_cost_complete=false -> amber caveat renders, "已扣编译开销" hidden
    const kpiStrip = await screen.findByTestId('proxy-kpi-strip');
    expect(within(kpiStrip).getByTestId('proxy-kpi-incomplete-operating-cost-badge')).toHaveTextContent('上限估算');
    expect(within(kpiStrip).getByTestId('proxy-kpi-incomplete-operating-cost-warning')).toHaveTextContent(
      '净节省（不含 4 次未定价编译调用）',
    );
    expect(within(kpiStrip).queryByText('已扣编译开销')).not.toBeInTheDocument();

    // Switch to Ledger scope: operating_cost_complete=true -> caveat hidden, "已扣编译开销" shown
    const scopeBar = screen.getByTestId('proxy-kpi-scope-bar');
    fireEvent.click(within(scopeBar).getByRole('button', { name: '历史账本 Ledger' }));

    expect(within(kpiStrip).queryByTestId('proxy-kpi-incomplete-operating-cost-badge')).not.toBeInTheDocument();
    expect(within(kpiStrip).queryByTestId('proxy-kpi-incomplete-operating-cost-warning')).not.toBeInTheDocument();
    expect(within(kpiStrip).getByText('已扣编译开销')).toBeInTheDocument();
  });
});
