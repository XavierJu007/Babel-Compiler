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
import {
  MAX_RETIRED_INSTANCES,
  extractSnapshotCursor,
  recordRetiredInstance,
  shouldAcceptSnapshot,
} from '../runtime/RuntimeContext';
import RequestInspectorDrawer from '../shared/components/RequestInspectorDrawer';
import InsightsPage from './insights/InsightsPage';

function makeR5Health(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.4.0',
    instance_id: 'babel-inst-A',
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

function makeR5Logs(h: HealthResponse, logs: ProxyLog[] = []): ProxyLogsResponse {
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

function makeSavingsSeries(overrides: Partial<SavingsSeries> = {}): SavingsSeries {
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
      total_sent_tokens: 10000, // differs from counterfactual 8,000 so separate sent summary renders
      adopted_orig_tokens: 6000,
      saved_tokens: 2000,
      full_traffic_savings_rate_pct: 20.0,
      hit_only_compression_rate_pct: 33.3,
      passthrough_ratio_pct: 40.0,
    },
    ...overrides,
  };
}

describe('Round 5 Frontend Closure Regressions (R5-P2-05, R5-P2-06, R5-P2-07)', () => {
  beforeEach(() => {
    localStorage.clear();
    clearBabelAuthToken();
    vi.restoreAllMocks();
  });

  it('R5-P2-05: rejects delayed /api/logs from retired instance A after server restarts as instance B', async () => {
    const baseMs = 1_700_000_000_000;
    let fakeNow = baseMs + 50;
    vi.spyOn(Date, 'now').mockImplementation(() => fakeNow);

    const instAInitialHealth = makeR5Health({
      instance_id: 'babel-inst-A',
      snapshot_seq: 9,
      server_time_unix: 1700000000,
    });
    const instAInitialLogs = makeR5Logs(instAInitialHealth, [makeLog('a-9', 'Inst A Initial Client')]);

    // Delayed /api/logs from instance A (even with higher snapshot_seq=10 and later server_time_unix)
    const instADelayedLogs = makeR5Logs(
      makeR5Health({
        instance_id: 'babel-inst-A',
        snapshot_seq: 10,
        server_time_unix: 1700000001,
        metrics: {
          ...makeR5Health().metrics,
          requests_total: 14,
          adopted_total: 8,
          adopted_saved_tokens_total: 4200,
        },
        roi: {
          ...makeR5Health().roi,
          requests: 14,
          received_requests: 14,
          completed_requests: 14,
          successful_requests: 14,
          adopted_requests: 8,
          adopted_saved_tokens: 4200,
          net_saved_usd: 0.012,
        },
      }),
      [makeLog('a-10', 'Delayed Inst A Client')],
    );

    // Server restarts as instance B (snapshot_seq resets to 1)
    const instBHealth = makeR5Health({
      instance_id: 'babel-inst-B',
      snapshot_seq: 1,
      server_time_unix: 1700000001,
      metrics: {
        ...makeR5Health().metrics,
        requests_total: 2,
        adopted_total: 1,
        adopted_saved_tokens_total: 640,
      },
      roi: {
        ...makeR5Health().roi,
        requests: 2,
        received_requests: 2,
        completed_requests: 2,
        successful_requests: 2,
        adopted_requests: 1,
        adopted_saved_tokens: 640,
        net_saved_usd: 0.002,
      },
    });

    const instBNextLogs = makeR5Logs(
      makeR5Health({
        ...instBHealth,
        snapshot_seq: 2,
        metrics: {
          ...instBHealth.metrics,
          requests_total: 3,
          adopted_total: 2,
          adopted_saved_tokens_total: 980,
        },
        roi: {
          ...instBHealth.roi,
          requests: 3,
          received_requests: 3,
          completed_requests: 3,
          successful_requests: 3,
          adopted_requests: 2,
          adopted_saved_tokens: 980,
          net_saved_usd: 0.003,
        },
      }),
      [makeLog('b-2', 'Active Inst B Client')],
    );

    let phase: 'initial' | 'restart-race' | 'inst-B-steady' = 'initial';
    let raceLogsCalls = 0;
    let raceHealthCalls = 0;
    let resolveDelayedInstALogs!: (res: Response) => void;
    let resolveInstBHealth!: (res: Response) => void;

    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        if (phase === 'initial') {
          return Promise.resolve(
            new Response(JSON.stringify(instAInitialHealth), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            }),
          );
        }
        if (phase === 'restart-race') {
          raceHealthCalls += 1;
          return new Promise<Response>((resolve) => {
            resolveInstBHealth = resolve;
          });
        }
        return Promise.resolve(
          new Response(JSON.stringify(instBHealth), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          }),
        );
      }
      if (url.includes('/api/logs')) {
        if (phase === 'initial') {
          return Promise.resolve(
            new Response(JSON.stringify(instAInitialLogs), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            }),
          );
        }
        if (phase === 'restart-race') {
          raceLogsCalls += 1;
          return new Promise<Response>((resolve) => {
            resolveDelayedInstALogs = resolve;
          });
        }
        return Promise.resolve(
          new Response(JSON.stringify(instBNextLogs), {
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
      expect(within(stream).getByText('Inst A Initial Client')).toBeInTheDocument();
    });

    // Enter restart race: /api/logs starts against instance A before restart
    phase = 'restart-race';
    fakeNow = baseMs + 100;
    fireEvent.click(within(stream).getByRole('button', { name: '刷新日志' }));
    await waitFor(() => {
      expect(raceLogsCalls).toBe(1);
    });

    // Instance A stops, Instance B starts; /healthz runs against Instance B
    fakeNow = baseMs + 500;
    act(() => {
      window.dispatchEvent(new CustomEvent('babel:health-refresh'));
    });
    await waitFor(() => {
      expect(raceHealthCalls).toBe(1);
    });

    // Instance B /healthz resolves -> Instance B becomes active, Instance A is retired!
    fakeNow = baseMs + 600;
    await act(async () => {
      resolveInstBHealth(
        new Response(JSON.stringify(instBHealth), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    await waitFor(() => {
      expect(within(kpiStrip).getByText('640')).toBeInTheDocument();
      expect(within(kpiStrip).getByText('$0.0020')).toBeInTheDocument();
    });

    // Delayed /api/logs from retired instance A arrives later -> MUST BE REJECTED!
    fakeNow = baseMs + 900;
    await act(async () => {
      resolveDelayedInstALogs(
        new Response(JSON.stringify(instADelayedLogs), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    // Instance B stays active; retired instance A's metrics and logs are never applied
    expect(within(kpiStrip).getByText('640')).toBeInTheDocument();
    expect(within(kpiStrip).queryByText('4,200')).not.toBeInTheDocument();
    expect(within(stream).queryByText('Delayed Inst A Client')).not.toBeInTheDocument();

    // Subsequent fresh /api/logs from active instance B (seq=2) is accepted normally
    phase = 'inst-B-steady';
    fakeNow = baseMs + 1000;
    fireEvent.click(within(stream).getByRole('button', { name: '刷新日志' }));

    await waitFor(() => {
      expect(within(kpiStrip).getByText('980')).toBeInTheDocument();
      expect(within(stream).getByText('Active Inst B Client')).toBeInTheDocument();
    });
  });

  it('R5-P2-05 cursor invariants: blocks retired IDs regardless of timestamp, blocks earlier-started unseen pre-restart swap, and bounds retired set', () => {
    const retired = new Set<string>(['inst-A']);
    const activeB = extractSnapshotCursor(
      { instance_id: 'inst-B', snapshot_seq: 1, server_time_unix: 1700000010 },
      500,
    );

    // 1. Retired inst-A is ALWAYS rejected, even with higher server_time_unix and startedAt
    const lateRetiredA = extractSnapshotCursor(
      { instance_id: 'inst-A', snapshot_seq: 99, server_time_unix: 1700000099 },
      999,
    );
    expect(shouldAcceptSnapshot(lateRetiredA, activeB, retired)).toEqual({
      accept: false,
      instanceChanged: false,
    });

    // 2. Unseen pre-restart instance started earlier than active B without strictly newer server time is rejected
    const unseenPreRestart = extractSnapshotCursor(
      { instance_id: 'inst-0', snapshot_seq: 50, server_time_unix: 1700000010 },
      100,
    );
    expect(shouldAcceptSnapshot(unseenPreRestart, activeB, retired)).toEqual({
      accept: false,
      instanceChanged: false,
    });

    // 3. Genuine newer restart inst-C (not retired, started later) is accepted
    const newerRestartC = extractSnapshotCursor(
      { instance_id: 'inst-C', snapshot_seq: 1, server_time_unix: 1700000010 },
      700,
    );
    expect(shouldAcceptSnapshot(newerRestartC, activeB, retired)).toEqual({
      accept: true,
      instanceChanged: true,
    });

    // 4. Bounded FIFO eviction keeps retired set <= MAX_RETIRED_INSTANCES
    const bounded = new Set<string>();
    for (let i = 0; i < MAX_RETIRED_INSTANCES + 5; i += 1) {
      recordRetiredInstance(bounded, `inst-${i}`);
    }
    expect(bounded.size).toBe(MAX_RETIRED_INSTANCES);
    expect(bounded.has('inst-0')).toBe(false);
    expect(bounded.has(`inst-${MAX_RETIRED_INSTANCES + 4}`)).toBe(true);
  });

  it('R5-P2-06: displays 上游实报计费 ONLY for pure-provider windows and truthful mixed/local labels otherwise', async () => {
    // 1. Pure-provider window: metering_quality.sent === 'provider' AND estimated_requests === 0
    const pureProviderSeries = makeSavingsSeries({
      proxy_actual: {
        requests: 10,
        adopted_requests: 6,
        passthrough_requests: 4,
        total_orig_tokens: 10000,
        total_sent_tokens: 9200,
        adopted_orig_tokens: 6000,
        saved_tokens: 2000,
        full_traffic_savings_rate_pct: 20.0,
        hit_only_compression_rate_pct: 33.3,
        passthrough_ratio_pct: 40.0,
      },
      net_savings: {
        original_estimated_cost_usd: 0.03,
        proxy_gross_saved_usd: 0.006,
        compiler_cost_usd: 0.001,
        validator_cost_usd: 0,
        net_saved_usd: 0.005,
        net_cost_reduction_pct: 16.7,
        compiler_cost_ratio_pct: 16.7,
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
        by_metering: { exact_requests: 10, estimated_requests: 0 },
      },
    });

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(pureProviderSeries);
    const { unmount } = render(<InsightsPage health={makeR5Health()} authRevision={0} />);

    const pureEl = await screen.findByTestId('insights-provider-sent-tokens');
    expect(pureEl).toHaveAttribute('data-sent-source', 'provider');
    expect(pureEl).toHaveTextContent('上游实报发送：9,200 tokens');
    expect(pureEl).toHaveTextContent('上游实报计费');
    unmount();

    // 2. Mixed-source window (8,000 provider + 2,000 tokenizer -> conservative sent='tokenizer', estimated_requests=2)
    const mixedSeries = makeSavingsSeries({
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
        currency: 'USD',
      },
      breakdowns: {
        by_metering: { exact_requests: 8, estimated_requests: 2 },
      },
    });

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(mixedSeries);
    const mixedRender = render(<InsightsPage health={makeR5Health()} authRevision={0} />);

    const mixedEl = await screen.findByTestId('insights-provider-sent-tokens');
    expect(mixedEl).toHaveAttribute('data-sent-source', 'mixed');
    expect(mixedEl).toHaveTextContent('实发 Token（含本地估算）：10,000 tokens');
    expect(mixedEl).not.toHaveTextContent('上游实报计费');
    expect(mixedEl).not.toHaveTextContent('上游实报');
    mixedRender.unmount();

    // 3. Mixed window where sent='provider' but estimated_requests > 0 -> MUST NOT claim pure 上游实报计费
    const providerSentWithEstimatedReqs = makeSavingsSeries({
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
        currency: 'USD',
      },
      breakdowns: {
        by_metering: { exact_requests: 4, estimated_requests: 6 },
      },
    });

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(providerSentWithEstimatedReqs);
    const providerMixRender = render(<InsightsPage health={makeR5Health()} authRevision={0} />);

    const providerMixEl = await screen.findByTestId('insights-provider-sent-tokens');
    expect(providerMixEl).toHaveAttribute('data-sent-source', 'mixed');
    expect(providerMixEl).toHaveTextContent('实发 Token（含本地估算）：10,000 tokens');
    expect(providerMixEl).not.toHaveTextContent('上游实报计费');
    expect(providerMixEl).not.toHaveTextContent('上游实报');
    providerMixRender.unmount();

    // 4. Local-only estimated window -> renders 实发 Token（本地估算）
    const localOnlySeries = makeSavingsSeries({
      net_savings: {
        original_estimated_cost_usd: 0.03,
        proxy_gross_saved_usd: 0.006,
        compiler_cost_usd: 0.001,
        validator_cost_usd: 0,
        net_saved_usd: 0.005,
        net_cost_reduction_pct: 16.7,
        compiler_cost_ratio_pct: 16.7,
        upstream_cache_saved_usd: 0,
        metering_precision: 'estimated',
        metering_quality: {
          original: 'heuristic',
          sent: 'heuristic',
          savings: 'estimated',
          pricing: 'profile_estimate',
        },
        pricing_snapshot_applied: false,
        pricing_configured: true,
        currency: 'USD',
      },
      breakdowns: {
        by_metering: { exact_requests: 0, estimated_requests: 10 },
      },
    });

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(localOnlySeries);
    render(<InsightsPage health={makeR5Health()} authRevision={0} />);

    const localEl = await screen.findByTestId('insights-provider-sent-tokens');
    expect(localEl).toHaveAttribute('data-sent-source', 'estimated');
    expect(localEl).toHaveTextContent('实发 Token（本地估算）：10,000 tokens');
    expect(localEl).not.toHaveTextContent('上游实报计费');
    expect(localEl).not.toHaveTextContent('上游实报');
  });

  it('R5-P2-07: renders duplicate_backref (重复引用去重) and cached post-repair reused_validation attempt cleanly in RequestInspectorDrawer', () => {
    const record: ProxyLog = {
      id: 'r5-p2-07-1',
      timestamp: '2026-12-13 12:15:00',
      protocol: 'openai',
      client_name: 'Codex CLI',
      upstream_model: 'gpt-4o',
      dialect: 'babel',
      decision: 'local_fast',
      reason_code: 'adopted_local',
      reason_label: '重复内容引用去重',
      validation_method: 'duplicate_backref',
      role: 'tool',
      original: 'Duplicate tool payload text',
      compiled: '[ref:tool#1]',
      ratio: '-82.0%',
      cache_hit: false,
      redacted: false,
      block_reasons: [
        {
          role: 'tool',
          strategy: 'local_fast',
          reason_code: 'adopted_local',
          reason_label: '重复工具结果引用去重',
          validation_method: 'duplicate_backref',
        },
      ],
      stages: [
        {
          name: 'dedup_guard',
          label: '重复引用结构校验',
          executed: true,
          status: 'passed',
          duration_ms: 0.4,
          method: 'duplicate_backref',
          detail: '重复内容引用去重（内容哈希一致，未运行语义审计）',
        },
        {
          name: 'validate',
          label: '结构与语义校验',
          executed: false,
          status: 'reused_validation',
          duration_ms: 0,
          method: 'reused_validation',
          final_disposition: 'adopted_after_repair',
          detail: '字面量修复后命中已验证缓存，复用先前通过结果',
          attempts: [
            {
              attempt: 1,
              method: 'local_guards',
              status: 'failed',
              detail: '缺失字面量',
            },
            {
              attempt: 1,
              method: 'literal_repair',
              status: 'repaired',
              detail: '自动恢复缺失字面量',
            },
            {
              attempt: 2,
              method: 'reused_validation',
              status: 'reused_validation',
              detail: '修复后结果命中缓存校验',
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

    const dedupRow = checklist.querySelector('[data-stage-name="dedup_guard"]');
    expect(dedupRow).toHaveAttribute('data-stage-method', 'duplicate_backref');
    expect(dedupRow).toHaveTextContent('重复引用去重');

    const validateRow = checklist.querySelector('[data-stage-name="validate"]');
    expect(validateRow).toHaveAttribute('data-stage-status', 'reused_validation');
    expect(validateRow).toHaveTextContent('尝试 #1 未通过 → 自动字面量修复 → 尝试 #2 复用缓存校验');
    expect(validateRow).toHaveTextContent('修复后采用');

    const whyBox = within(drawer).getByTestId('inspector-why-box');
    expect(whyBox).toHaveTextContent('校验方式：重复引用去重（内容哈希一致，未运行语义审计）');
    expect(within(drawer).getByTestId('inspector-block-reasons')).toHaveTextContent('(重复引用去重)');

    // Pipeline tab also maps duplicate_backref and reused_validation attempt cleanly
    fireEvent.click(within(drawer).getByRole('tab', { name: '处理过程' }));
    const pipelinePanel = screen.getByRole('tabpanel');
    expect(pipelinePanel).toHaveTextContent('重复引用去重');
    const attemptsList = within(pipelinePanel).getByTestId('stage-attempts-list');
    expect(attemptsList).toHaveTextContent('尝试 #2 复用缓存校验');
    expect(attemptsList).not.toHaveTextContent('(reused_validation)');
  });
});
