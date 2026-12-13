import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, clearBabelAuthToken } from '../api/client';
import type {
  HealthResponse,
  ProxyLog,
  ProxyLogsResponse,
  SavingsSeries,
} from '../api/types';
import App from '../App';
import { ToastProvider } from '../components/ui/ToastProvider';
import RequestInspectorDrawer from '../shared/components/RequestInspectorDrawer';
import InsightsPage from './insights/InsightsPage';

function makeR4Health(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.4.0',
    instance_id: 'babel-inst-1',
    snapshot_seq: 9,
    server_time_unix: 1700000000,
    compiler_status: 'ready',
    proxy_mode: 'active',
    policy_mode: 'active',
    experiment_state: 'idle',
    strategy_preset: 'balanced',
    configured_preset: 'balanced',
    policy_revision: 5,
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
      warmup_outstanding: 0,
      warmup_in_flight: 0,
      warmup_queue_depth: 0,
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
      compiler_calls_total: 2,
      compiler_prompt_tokens_total: 500,
      compiler_completion_tokens_total: 200,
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
      compiler_calls: 2,
      compiler_input_tokens: 500,
      compiler_output_tokens: 200,
      compiler_total_tokens: 700,
      net_saved_tokens: 2800,
      upstream_prompt_tokens: 6500,
      upstream_cached_tokens: 0,
      upstream_cache_creation_tokens: 0,
      break_even_reached: true,
      pricing_configured: true,
      compiler_cost_usd: 0.0001,
      compiler_cost_usd_exact: 0.0001,
      consumer_gross_saved_usd: 0.0105,
      upstream_cache_saved_usd: 0,
      net_saved_usd: 0.0104,
      net_saved_usd_exact: 0.0104,
      combined_saved_usd: 0.0104,
      roi_multiple: 105,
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
      compiler_input_usd_per_1m: 0.14,
      compiler_output_usd_per_1m: 0.28,
      consumer_input_usd_per_1m: 3,
      cache_read_discount: 0.9,
    },
    cache: { entries: 4, bytes: 1024 },
    ...overrides,
  };
}

function makeR4Logs(h: HealthResponse, logs: ProxyLog[] = []): ProxyLogsResponse {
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
    effective_policy: h.effective_policy ?? h.proxy_speed,
    override_sources: h.override_sources,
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
      entries: logs.length,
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
    logs,
    pagination: {
      page: 1,
      page_size: 20,
      total_logs: logs.length,
      filtered_total: logs.length,
      total_pages: 1,
    },
  };
}

function makeLog(id: string, clientName: string): ProxyLog {
  return {
    id,
    timestamp: '2026-12-13 12:00:00',
    protocol: 'anthropic',
    client_name: clientName,
    upstream_model: 'claude-sonnet-4',
    dialect: 'babel',
    decision: 'adopted',
    reason_code: 'adopted_cache',
    reason_label: '命中编译缓存',
    role: 'system',
    original: 'orig',
    compiled: 'comp',
    ratio: '-30.0%',
    cache_hit: true,
    redacted: false,
  };
}

describe('Round 4 Frontend Closure Regressions (R4-P2-06, R4-P2-13, R4-P2-04, R4-P2-07)', () => {
  beforeEach(() => {
    localStorage.clear();
    clearBabelAuthToken();
    vi.restoreAllMocks();
  });

  it('R4-P2-06: rejects equal-second older logs snapshot (seq=10) arriving after newer health (seq=11), and immediately accepts restarted instance_id', async () => {
    const baseMs = 1_700_000_000_000;
    let fakeNow = baseMs + 50;
    vi.spyOn(Date, 'now').mockImplementation(() => fakeNow);

    const initialHealth = makeR4Health({
      instance_id: 'babel-inst-1',
      snapshot_seq: 9,
      server_time_unix: 1700000000,
    });
    const initialLogs = makeR4Logs(initialHealth, [makeLog('log-9', 'Baseline Seq 9 Client')]);

    // 12:00:00.100 — older logs snapshot captured at seq=10, same server_time_unix=1700000000
    const olderSeq10Health = makeR4Health({
      instance_id: 'babel-inst-1',
      snapshot_seq: 10,
      server_time_unix: 1700000000,
      metrics: {
        ...makeR4Health().metrics,
        requests_total: 12,
        adopted_total: 7,
        adopted_saved_tokens_total: 4200,
      },
      roi: {
        ...makeR4Health().roi,
        requests: 12,
        received_requests: 12,
        completed_requests: 12,
        successful_requests: 12,
        adopted_requests: 7,
        adopted_saved_tokens: 4200,
        net_saved_usd: 0.012,
      },
    });
    const olderSeq10Logs = makeR4Logs(olderSeq10Health, [makeLog('log-10', 'Stale Seq 10 Client')]);

    // 12:00:00.500 — newer health snapshot captured at seq=11, SAME server_time_unix=1700000000
    const newerSeq11Health = makeR4Health({
      instance_id: 'babel-inst-1',
      snapshot_seq: 11,
      server_time_unix: 1700000000,
      metrics: {
        ...makeR4Health().metrics,
        requests_total: 25,
        adopted_total: 18,
        adopted_saved_tokens_total: 12800,
      },
      roi: {
        ...makeR4Health().roi,
        requests: 25,
        received_requests: 25,
        completed_requests: 25,
        successful_requests: 25,
        adopted_requests: 18,
        adopted_saved_tokens: 12800,
        net_saved_usd: 0.038,
      },
    });

    // Server restart — brand new instance_id with reset snapshot_seq=1 (< 11), SAME second
    const restartedInst2Health = makeR4Health({
      instance_id: 'babel-inst-2',
      snapshot_seq: 1,
      server_time_unix: 1700000000,
      metrics: {
        ...makeR4Health().metrics,
        requests_total: 2,
        adopted_total: 1,
        adopted_saved_tokens_total: 640,
      },
      roi: {
        ...makeR4Health().roi,
        requests: 2,
        received_requests: 2,
        completed_requests: 2,
        successful_requests: 2,
        adopted_requests: 1,
        adopted_saved_tokens: 640,
        net_saved_usd: 0.002,
      },
    });
    const restartedInst2Logs = makeR4Logs(restartedInst2Health, [makeLog('log-r1', 'Restarted Inst 2 Client')]);

    let phase: 'initial' | 'race' | 'restarted' = 'initial';
    let raceHealthCalls = 0;
    let raceLogsCalls = 0;
    let resolveDelayedSeq10Logs!: (res: Response) => void;
    let resolveNewerSeq11Health!: (res: Response) => void;

    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        if (phase === 'initial') {
          return Promise.resolve(
            new Response(JSON.stringify(initialHealth), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            }),
          );
        }
        if (phase === 'race') {
          raceHealthCalls += 1;
          return new Promise<Response>((resolve) => {
            resolveNewerSeq11Health = resolve;
          });
        }
        return Promise.resolve(
          new Response(JSON.stringify(restartedInst2Health), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          }),
        );
      }
      if (url.includes('/api/logs')) {
        if (phase === 'initial') {
          return Promise.resolve(
            new Response(JSON.stringify(initialLogs), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            }),
          );
        }
        if (phase === 'race') {
          raceLogsCalls += 1;
          return new Promise<Response>((resolve) => {
            resolveDelayedSeq10Logs = resolve;
          });
        }
        return Promise.resolve(
          new Response(JSON.stringify(restartedInst2Logs), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          }),
        );
      }
      return Promise.resolve(new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } }));
    });

    render(<App initialTab="proxy" />);

    const kpiStrip = await screen.findByTestId('proxy-kpi-strip');
    const stream = await screen.findByTestId('live-request-stream');

    await waitFor(() => {
      expect(within(kpiStrip).getByText('3,500')).toBeInTheDocument();
      expect(within(stream).getByText('Baseline Seq 9 Client')).toBeInTheDocument();
    });

    // Enter equal-second race window (all within server_time_unix = 1700000000)
    phase = 'race';

    // 12:00:00.100: Start /api/logs request that captures older snapshot_seq=10
    fakeNow = baseMs + 100;
    fireEvent.click(within(stream).getByRole('button', { name: '刷新日志' }));
    await waitFor(() => {
      expect(raceLogsCalls).toBe(1);
    });

    // 12:00:00.500: Start /healthz request that captures newer snapshot_seq=11
    fakeNow = baseMs + 500;
    act(() => {
      window.dispatchEvent(new CustomEvent('babel:health-refresh'));
    });
    await waitFor(() => {
      expect(raceHealthCalls).toBe(1);
    });

    // 12:00:00.600: Health (snapshot_seq=11) arrives FIRST
    fakeNow = baseMs + 600;
    await act(async () => {
      resolveNewerSeq11Health(
        new Response(JSON.stringify(newerSeq11Health), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    await waitFor(() => {
      expect(within(kpiStrip).getByText('12,800')).toBeInTheDocument();
      expect(within(kpiStrip).getByText('$0.038')).toBeInTheDocument();
    });

    // 12:00:00.900: Older logs (snapshot_seq=10, same server_time_unix) arrives LATER
    fakeNow = baseMs + 900;
    await act(async () => {
      resolveDelayedSeq10Logs(
        new Response(JSON.stringify(olderSeq10Logs), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    // Must be REJECTED: metrics remain on seq=11 (12,800 / $0.038) and stale seq=10 log is ignored!
    expect(within(kpiStrip).getByText('12,800')).toBeInTheDocument();
    expect(within(kpiStrip).getByText('$0.038')).toBeInTheDocument();
    expect(within(kpiStrip).queryByText('4,200')).not.toBeInTheDocument();
    expect(within(stream).getByText('Baseline Seq 9 Client')).toBeInTheDocument();
    expect(within(stream).queryByText('Stale Seq 10 Client')).not.toBeInTheDocument();

    // Server restarts with a new instance_id ('babel-inst-2') and reset snapshot_seq=1 -> accepted immediately!
    phase = 'restarted';
    fakeNow = baseMs + 950;
    fireEvent.click(within(stream).getByRole('button', { name: '刷新日志' }));

    await waitFor(() => {
      expect(within(kpiStrip).getByText('640')).toBeInTheDocument();
      expect(within(stream).getByText('Restarted Inst 2 Client')).toBeInTheDocument();
    });
  });

  it('R4-P2-06 fallback: when snapshot_seq is absent, orders equal-second snapshots by request-start startedAt (not late receipt Date.now())', async () => {
    const baseMs = 1_700_000_000_000;
    let fakeNow = baseMs + 50;
    vi.spyOn(Date, 'now').mockImplementation(() => fakeNow);

    const legacyInitialHealth = makeR4Health({
      instance_id: undefined,
      snapshot_seq: undefined,
      server_time_unix: 1700000000,
    });
    const legacyInitialLogs = makeR4Logs(legacyInitialHealth, [makeLog('legacy-1', 'Legacy Initial Client')]);

    const legacyOlderLogs = makeR4Logs(
      makeR4Health({
        instance_id: undefined,
        snapshot_seq: undefined,
        server_time_unix: 1700000000,
        metrics: { ...makeR4Health().metrics, adopted_saved_tokens_total: 1111 },
        roi: { ...makeR4Health().roi, adopted_saved_tokens: 1111, net_saved_usd: 0.003 },
      }),
      [makeLog('legacy-stale', 'Legacy Stale Client')],
    );

    const legacyNewerHealth = makeR4Health({
      instance_id: undefined,
      snapshot_seq: undefined,
      server_time_unix: 1700000000,
      metrics: { ...makeR4Health().metrics, adopted_saved_tokens_total: 9999 },
      roi: { ...makeR4Health().roi, adopted_saved_tokens: 9999, net_saved_usd: 0.029 },
    });

    let phase: 'initial' | 'race' = 'initial';
    let raceHealthCalls = 0;
    let raceLogsCalls = 0;
    let resolveDelayedLegacyLogs!: (res: Response) => void;
    let resolveNewerLegacyHealth!: (res: Response) => void;

    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        if (phase === 'initial') {
          return Promise.resolve(
            new Response(JSON.stringify(legacyInitialHealth), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            }),
          );
        }
        raceHealthCalls += 1;
        return new Promise<Response>((resolve) => {
          resolveNewerLegacyHealth = resolve;
        });
      }
      if (url.includes('/api/logs')) {
        if (phase === 'initial') {
          return Promise.resolve(
            new Response(JSON.stringify(legacyInitialLogs), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            }),
          );
        }
        raceLogsCalls += 1;
        return new Promise<Response>((resolve) => {
          resolveDelayedLegacyLogs = resolve;
        });
      }
      return Promise.resolve(new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } }));
    });

    render(<App initialTab="proxy" />);

    const kpiStrip = await screen.findByTestId('proxy-kpi-strip');
    const stream = await screen.findByTestId('live-request-stream');

    await waitFor(() => {
      expect(within(stream).getByText('Legacy Initial Client')).toBeInTheDocument();
    });

    phase = 'race';

    // 12:00:00.100: older /api/logs request starts (startedAt = baseMs + 100)
    fakeNow = baseMs + 100;
    fireEvent.click(within(stream).getByRole('button', { name: '刷新日志' }));
    await waitFor(() => {
      expect(raceLogsCalls).toBe(1);
    });

    // 12:00:00.500: newer /healthz request starts (startedAt = baseMs + 500)
    fakeNow = baseMs + 500;
    act(() => {
      window.dispatchEvent(new CustomEvent('babel:health-refresh'));
    });
    await waitFor(() => {
      expect(raceHealthCalls).toBe(1);
    });

    // 12:00:00.600: newer /healthz arrives first
    fakeNow = baseMs + 600;
    await act(async () => {
      resolveNewerLegacyHealth(
        new Response(JSON.stringify(legacyNewerHealth), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    await waitFor(() => {
      expect(within(kpiStrip).getByText('9,999')).toBeInTheDocument();
    });

    // 12:00:00.900: delayed /api/logs arrives later, but its captured startedAt (100) < health startedAt (500)
    fakeNow = baseMs + 900;
    await act(async () => {
      resolveDelayedLegacyLogs(
        new Response(JSON.stringify(legacyOlderLogs), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(within(kpiStrip).getByText('9,999')).toBeInTheDocument();
    expect(within(kpiStrip).queryByText('1,111')).not.toBeInTheDocument();
    expect(within(stream).queryByText('Legacy Stale Client')).not.toBeInTheDocument();
  });

  it('R4-P2-13: renders Insights flow bar on consistent counterfactual basis (30% green bar) and shows provider-reported total_sent_tokens (1,100) separately', async () => {
    const series: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700086400,
      points: [
        {
          t: 1700000000,
          proxy_orig: 1000,
          proxy_saved: 300,
          compile_orig: 0,
          compile_saved: 0,
          dry_run_orig: 0,
          dry_run_saved: 0,
          events: 1,
        },
      ],
      totals: {
        orig_tokens: 1000,
        saved_tokens: 300,
        ratio_pct: 30,
        proxy_orig: 1000,
        proxy_saved: 300,
        compile_saved: 0,
        dry_run_orig: 0,
        dry_run_saved: 0,
        events: 1,
      },
      note: '',
      proxy_actual: {
        requests: 1,
        adopted_requests: 1,
        passthrough_requests: 0,
        total_orig_tokens: 1000,
        total_sent_tokens: 1100, // Provider-reported usage > local counterfactual original!
        adopted_orig_tokens: 1000,
        saved_tokens: 300,
        full_traffic_savings_rate_pct: 30.0,
        hit_only_compression_rate_pct: 30.0,
        passthrough_ratio_pct: 0,
      },
      net_savings: {
        original_estimated_cost_usd: 0.003,
        proxy_gross_saved_usd: 0.0009,
        compiler_cost_usd: 0.0001,
        validator_cost_usd: 0,
        net_saved_usd: 0.0008,
        net_cost_reduction_pct: 26.7,
        compiler_cost_ratio_pct: 11.1,
        upstream_cache_saved_usd: 0,
        metering_precision: 'exact',
        metering_quality: {
          original: 'provider',
          sent: 'provider',
          savings: 'derived',
          pricing: 'model_snapshot',
        },
        pricing_snapshot_applied: true,
        pricing_configured: true,
        currency: 'USD',
      },
      breakdowns: {
        by_metering: {
          exact_requests: 1,
          estimated_requests: 0,
        },
      },
    };

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(series);

    render(<InsightsPage health={makeR4Health()} authRevision={0} />);

    const flowBar = await screen.findByTestId('insights-token-flow-bar');
    const savedBar = within(flowBar).getByTestId('insights-flow-saved-bar');
    const remainingBar = within(flowBar).getByTestId('insights-flow-remaining-bar');

    await waitFor(() => {
      expect(savedBar).toHaveStyle({ width: '30%' });
      expect(remainingBar).toHaveStyle({ width: '70%' });
    });

    expect(flowBar).toHaveTextContent('估算口径对比');
    expect(flowBar).toHaveTextContent('原始估算 1,000 tokens → 压缩后估算 700 tokens');
    expect(flowBar).toHaveTextContent('实际代理节省 300');

    const providerSent = within(flowBar).getByTestId('insights-provider-sent-tokens');
    expect(providerSent).toHaveTextContent('上游实报发送：1,100 tokens');
  });

  it('R4-P2-04: surfaces granular request, model-call, and workbench detail drops while clarifying aggregate completeness', async () => {
    const series: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700086400,
      points: [],
      totals: {
        orig_tokens: 10000,
        saved_tokens: 2000,
        ratio_pct: 20,
        proxy_saved: 2000,
        compile_saved: 0,
        dry_run_orig: 0,
        dry_run_saved: 0,
        events: 10,
      },
      note: '',
      coverage: {
        requested_start: 1700000000,
        effective_start: 1700000000,
        effective_end: 1700086400,
        complete: false,
        aggregate_complete: true,
        dropped_entries: 0,
        request_detail_dropped: 0,
        model_call_detail_dropped: 18,
        workbench_detail_dropped: 4,
        total_proxy_requests: 10,
        metered_requests: 10,
        unmetered_requests: 0,
        metering_coverage_pct: 100,
        contains_legacy_v1_data: false,
      },
    };

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(series);

    render(<InsightsPage health={makeR4Health()} authRevision={0} />);

    const coverageBar = await screen.findByTestId('insights-coverage-bar');
    expect(coverageBar).toHaveTextContent('部分明细已裁剪 (22 条)');

    const droppedCaption = within(coverageBar).getByTestId('insights-coverage-dropped-caption');
    expect(droppedCaption).toHaveTextContent('模型调用明细 18 条');
    expect(droppedCaption).toHaveTextContent('编译台明细 4 条');
    expect(droppedCaption).toHaveTextContent('窗口聚合总计仍完整');
  });

  it('R4-P2-07: renders reused_rejection (复用缓存拒绝) alongside reused_validation (复用缓存校验) in RequestInspectorDrawer', () => {
    const record: ProxyLog = {
      id: 'r4-p2-07-1',
      timestamp: '2026-12-13 12:05:00',
      protocol: 'openai',
      client_name: 'Codex CLI',
      upstream_model: 'gpt-4o',
      dialect: 'babel',
      decision: 'kept_original',
      reason_code: 'negative_cache_hit',
      reason_label: '命中负向校验缓存',
      role: 'tool',
      original: 'Original block text',
      compiled: 'Original block text',
      ratio: '0%',
      cache_hit: false,
      redacted: false,
      stages: [
        {
          name: 'tool_memo_validate',
          label: '工具结果备忘校验',
          executed: false,
          status: 'reused_validation',
          duration_ms: 0,
          method: 'reused_validation',
          final_disposition: 'reused_validation',
          detail: '命中工具结果备忘录，复用先前校验结果',
        },
        {
          name: 'validate',
          label: '结构与语义校验',
          executed: false,
          status: 'reused_rejection',
          duration_ms: 0,
          method: 'reused_rejection',
          final_disposition: 'reused_rejection',
          detail: '命中负向校验缓存，跳过重复校验并回退原文',
          attempts: [
            {
              attempt: 1,
              method: 'reused_rejection',
              status: 'reused_rejection',
              detail: '复用上次校验拒绝结论',
            },
          ],
        },
      ],
    };

    render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={record} onClose={() => {}} />
      </ToastProvider>,
    );

    const drawer = screen.getByTestId('request-inspector-drawer');
    const checklist = within(drawer).getByTestId('inspector-stage-checklist');

    const memoRow = checklist.querySelector('[data-stage-name="tool_memo_validate"]');
    expect(memoRow).toHaveAttribute('data-stage-status', 'reused_validation');
    expect(memoRow).toHaveTextContent('复用缓存校验');
    expect(memoRow).toHaveTextContent('—');

    const rejectRow = checklist.querySelector('[data-stage-name="validate"]');
    expect(rejectRow).toHaveAttribute('data-stage-status', 'reused_rejection');
    expect(rejectRow).toHaveTextContent('复用缓存拒绝');
    expect(rejectRow).toHaveTextContent('尝试 #1 复用缓存拒绝');
    expect(rejectRow).toHaveTextContent('—');
    expect(rejectRow).not.toHaveTextContent('失败');

    // Pipeline tab also renders reused_rejection badge, method, and attempt cleanly
    fireEvent.click(within(drawer).getByRole('tab', { name: '处理过程' }));
    const attemptsList = within(drawer).getByTestId('stage-attempts-list');
    expect(attemptsList).toHaveTextContent('尝试 #1 复用缓存拒绝');
    expect(attemptsList).toHaveTextContent('复用上次校验拒绝结论');
  });
});
