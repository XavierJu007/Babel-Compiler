import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../api/client';
import type { HealthResponse, ProxyLog, ProxyLogsResponse } from '../api/types';
import { ToastProvider } from '../components/ui/ToastProvider';
import LiveRequestList, {
  MAX_INSPECTOR_DETAIL_CACHE,
  getCachedLogDetail,
  setCachedLogDetail,
} from '../features/proxy/components/LiveRequestList';
import OfflineBanner from '../shared/components/OfflineBanner';
import { LowPowerProvider } from './LowPowerContext';
import { RuntimeProvider, useRuntime } from './RuntimeContext';
import { useStaleSeconds } from './useStaleSeconds';

function makeHealth(): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.3.0',
    server_time_unix: 1700000100,
    compiler_status: 'ready',
    proxy_mode: 'active',
    policy_mode: 'active',
    experiment_state: 'idle',
    strategy_preset: 'balanced',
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
      requests_total: 1,
      adopted_total: 1,
      adopted_orig_tokens_total: 1000,
      adopted_saved_tokens_total: 300,
      fast_path_hit_total: 1,
      passthrough_total: 0,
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
      compile_samples_total: 1,
      compile_under_2s_total: 1,
      compile_over_2s_total: 0,
      compile_ms_window_count: 1,
      compile_ms_p50: 12,
      compile_ms_p95: 12,
      compile_ms_max: 12,
      local_fast_total: 1,
      cache_hit_total: 0,
      cache_miss_total: 1,
      cache_prefix_protected_total: 0,
      chunk_cache_hit_total: 0,
      upstream_prompt_tokens_total: 700,
      upstream_cached_tokens_total: 0,
      upstream_cache_creation_tokens_total: 0,
      compiler_calls_total: 0,
      compiler_prompt_tokens_total: 0,
      compiler_completion_tokens_total: 0,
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
      requests: 1,
      adopted_requests: 1,
      passthrough_requests: 0,
      adopted_saved_tokens: 300,
      compiler_calls: 0,
      compiler_input_tokens: 0,
      compiler_output_tokens: 0,
      compiler_total_tokens: 0,
      net_saved_tokens: 300,
      upstream_prompt_tokens: 700,
      upstream_cached_tokens: 0,
      upstream_cache_creation_tokens: 0,
      break_even_reached: true,
      pricing_configured: true,
      compiler_cost_usd: 0,
      compiler_cost_usd_exact: 0,
      consumer_gross_saved_usd: 0.0009,
      upstream_cache_saved_usd: 0,
      net_saved_usd: 0.0009,
      net_saved_usd_exact: 0.0009,
      combined_saved_usd: 0.0009,
      roi_multiple: 0,
      cost_break_even_reached: true,
      token_encoding: 'o200k_base',
      measurement_kind: 'exact',
      pricing_disclaimer: '',
      proxy_full_orig_tokens: 1000,
      proxy_full_sent_tokens: 700,
      full_traffic_savings_rate_pct: 30,
      hit_only_compression_rate_pct: 30,
    },
    breakdown: { by_role: {}, by_protocol: {} },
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
    cache: { entries: 0, bytes: 0 },
  };
}

function makeLog(id: string, overrides: Partial<ProxyLog> = {}): ProxyLog {
  return {
    id,
    timestamp: '10:00:00',
    protocol: 'anthropic',
    client_name: 'claude',
    upstream_model: 'claude-sonnet-4',
    dialect: 'mixed',
    role: 'system',
    original: '',
    compiled: '',
    cache_hit: false,
    redacted: false,
    mode: 'active',
    decision: 'adopted',
    reason: 'compiled',
    ratio: '-30%',
    elapsed_ms: 42,
    text_omitted: true,
    ...overrides,
  };
}

function makeLogsResponse(health: HealthResponse, logs: ProxyLog[]): ProxyLogsResponse {
  return {
    redact_enabled: true,
    circuit: health.circuit,
    concurrency: health.concurrency,
    adaptive_concurrency: health.adaptive_concurrency,
    proxy_speed: health.proxy_speed,
    metrics: health.metrics,
    roi: health.roi,
    breakdown: health.breakdown,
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
      upstream_openai: health.profile.upstream_openai,
      upstream_anthropic: health.profile.upstream_anthropic,
      upstream_gemini: health.profile.upstream_gemini,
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

describe('Sprint 5 Web Performance: staleSeconds isolation & LiveRequestList LRU cache', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('keeps RuntimeContext consumers free of 5s periodic re-renders while freshness badge ticks locally', () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-12-17T10:00:00.000Z'));

    let consumerRenders = 0;
    let badgeRenders = 0;

    function HeavyRuntimeConsumer() {
      const runtime = useRuntime();
      consumerRenders += 1;
      return <div data-testid="heavy-consumer">{runtime.connection}</div>;
    }

    function FreshnessBadgeProbe() {
      const { lastUpdatedAt, isOffline } = useRuntime();
      const staleSeconds = useStaleSeconds(lastUpdatedAt, isOffline);
      badgeRenders += 1;
      return <span data-testid="freshness-probe">已同步 {staleSeconds}s 前</span>;
    }

    render(
      <LowPowerProvider>
        <RuntimeProvider initialHealth={makeHealth()} disableAutoPolling>
          <HeavyRuntimeConsumer />
          <FreshnessBadgeProbe />
        </RuntimeProvider>
      </LowPowerProvider>,
    );

    expect(screen.getByTestId('freshness-probe')).toHaveTextContent('已同步 0s 前');
    const rendersAfterMount = consumerRenders;
    const badgeRendersAfterMount = badgeRenders;

    act(() => {
      vi.advanceTimersByTime(15_000);
    });

    expect(screen.getByTestId('freshness-probe')).toHaveTextContent('已同步 15s 前');
    expect(badgeRenders).toBeGreaterThan(badgeRendersAfterMount);
    // Crucial: RuntimeContext consumer must NOT have re-rendered during 15s of freshness ticks.
    expect(consumerRenders).toBe(rendersAfterMount);
  });

  it('ticks OfflineBanner staleSeconds every 1s offline without re-rendering unrelated RuntimeContext consumers', () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-12-17T10:00:00.000Z'));

    let consumerRenders = 0;

    function OfflineTriggerAndConsumer() {
      const { isOffline, reportConnectivityFailure } = useRuntime();
      consumerRenders += 1;
      return (
        <div>
          <span data-testid="offline-flag">{isOffline ? 'offline' : 'online'}</span>
          <button type="button" onClick={() => reportConnectivityFailure('connection refused')}>
            go-offline
          </button>
        </div>
      );
    }

    render(
      <LowPowerProvider>
        <RuntimeProvider initialHealth={makeHealth()} disableAutoPolling>
          <OfflineBanner />
          <OfflineTriggerAndConsumer />
        </RuntimeProvider>
      </LowPowerProvider>,
    );

    act(() => {
      vi.advanceTimersByTime(4_000);
    });
    fireEvent.click(screen.getByRole('button', { name: 'go-offline' }));

    expect(screen.getByTestId('offline-banner')).toHaveTextContent('当前显示的是 4 秒前的过期数据');
    const rendersAfterOffline = consumerRenders;

    act(() => {
      vi.advanceTimersByTime(3_000);
    });

    expect(screen.getByTestId('offline-banner')).toHaveTextContent('当前显示的是 7 秒前的过期数据');
    expect(consumerRenders).toBe(rendersAfterOffline);
  });

  it('bounds inspector detail cache to MAX_INSPECTOR_DETAIL_CACHE with true LRU eviction', () => {
    const cache = new Map<string, ProxyLog>();
    expect(MAX_INSPECTOR_DETAIL_CACHE).toBe(100);

    for (let i = 0; i < MAX_INSPECTOR_DETAIL_CACHE; i += 1) {
      setCachedLogDetail(cache, `log-${i}`, makeLog(`log-${i}`, { original: `orig-${i}` }));
    }
    expect(cache.size).toBe(MAX_INSPECTOR_DETAIL_CACHE);

    // Touch log-0 so it becomes most recently used; log-1 should now be evicted first.
    expect(getCachedLogDetail(cache, 'log-0')?.original).toBe('orig-0');

    setCachedLogDetail(cache, 'log-overflow', makeLog('log-overflow', { original: 'orig-overflow' }));
    expect(cache.size).toBe(MAX_INSPECTOR_DETAIL_CACHE);
    expect(cache.has('log-1')).toBe(false);
    expect(cache.has('log-0')).toBe(true);
    expect(cache.has('log-overflow')).toBe(true);
  });

  it('reuses cached log detail across inspector clicks without re-fetching', async () => {
    const health = makeHealth();
    const summaryLog = makeLog('req-lru-1');
    const logsResp = makeLogsResponse(health, [summaryLog]);

    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(logsResp);
    const detailSpy = vi.spyOn(apiClient, 'getLogDetail').mockResolvedValue({
      log: makeLog('req-lru-1', {
        text_omitted: false,
        original: 'FULL ORIGINAL PROMPT',
        compiled: 'COMPILED PROMPT',
      }),
    });

    render(
      <LowPowerProvider>
        <ToastProvider>
          <RuntimeProvider initialHealth={health} disableAutoPolling>
            <LiveRequestList authRevision={0} />
          </RuntimeProvider>
        </ToastProvider>
      </LowPowerProvider>,
    );

    const row = await screen.findByRole('button', { name: /claude/i });
    fireEvent.click(row);
    await waitFor(() => expect(detailSpy).toHaveBeenCalledTimes(1));

    // Close drawer and reopen same log -> served from detailsByIdRef LRU cache without re-fetching.
    fireEvent.click(screen.getByRole('button', { name: '关闭详情抽屉' }));
    fireEvent.click(row);
    await waitFor(() => expect(screen.getByRole('button', { name: '关闭详情抽屉' })).toBeInTheDocument());
    expect(detailSpy).toHaveBeenCalledTimes(1);
  });
});
