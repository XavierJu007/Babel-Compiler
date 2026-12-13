import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, clearBabelAuthToken } from '../api/client';
import type {
  HealthResponse,
  PersistenceHealth,
  ProxyLog,
  ProxyLogsResponse,
  SavingsSeries,
} from '../api/types';
import App from '../App';
import { ToastProvider } from '../components/ui/ToastProvider';
import PersistenceHealthBanner from '../shared/components/PersistenceHealthBanner';
import RequestInspectorDrawer from '../shared/components/RequestInspectorDrawer';
import { explainReason, inferReasonCode } from '../shared/formatting/reasons';
import InsightsPage from './insights/InsightsPage';
import WhyNotCompressedPanel from './insights/components/WhyNotCompressedPanel';
import ProxyPage from './proxy/ProxyPage';

function makeR3Health(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.3.0',
    server_time_unix: 1700000100,
    compiler_status: 'ready',
    proxy_mode: 'active',
    policy_mode: 'active',
    experiment_state: 'idle',
    strategy_preset: 'balanced',
    configured_preset: 'balanced',
    policy_revision: 4,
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
    persistence_health: {
      status: 'ok',
      last_success_at: '14:30:00',
      failed_reads: 0,
      failed_writes: 0,
      pending_events: 0,
    },
    ...overrides,
  };
}

function makeLogsFromHealth(h: HealthResponse, logs: ProxyLog[] = []): ProxyLogsResponse {
  return {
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
    persistence_health: h.persistence_health,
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

describe('Round 3 Stabilization Regressions (A-P1-04, A-P2-01, A-P2-03, A-P2-05, A-P2-07, A-P2-11, A-P2-12)', () => {
  beforeEach(() => {
    localStorage.clear();
    clearBabelAuthToken();
    vi.restoreAllMocks();
  });

  it('A-P2-07: delayed out-of-order older /api/logs response cannot overwrite newer metrics or logs on ProxyPage', async () => {
    const newerLog: ProxyLog = {
      id: 'log-newer-300',
      timestamp: '2026-12-13 15:05:00',
      protocol: 'anthropic',
      client_name: 'Claude Code Newer',
      upstream_model: 'claude-sonnet-4',
      dialect: 'babel',
      decision: 'adopted',
      reason_code: 'adopted_cache',
      reason_label: '命中编译缓存',
      role: 'system',
      original: 'orig',
      compiled: 'comp',
      ratio: '-35.0%',
      cache_hit: true,
      redacted: false,
    };
    const olderLog: ProxyLog = {
      id: 'log-older-100',
      timestamp: '2026-12-13 15:01:00',
      protocol: 'openai',
      client_name: 'Stale Old Client',
      upstream_model: 'gpt-4o',
      dialect: 'babel',
      decision: 'kept_original',
      reason_code: 'too_short',
      reason_label: '文本太短',
      role: 'user',
      original: 'short',
      compiled: 'short',
      ratio: '0%',
      cache_hit: false,
      redacted: false,
    };

    const newerHealth = makeR3Health({
      server_time_unix: 1700000300,
      metrics: {
        ...makeR3Health().metrics,
        requests_total: 42,
        adopted_total: 30,
        passthrough_total: 12,
        adopted_saved_tokens_total: 12800,
      },
      roi: {
        ...makeR3Health().roi,
        requests: 42,
        received_requests: 42,
        completed_requests: 42,
        successful_requests: 42,
        adopted_requests: 30,
        passthrough_requests: 12,
        adopted_saved_tokens: 12800,
        net_saved_usd: 0.038,
      },
    });
    const olderHealth = makeR3Health({
      server_time_unix: 1700000100,
      metrics: {
        ...makeR3Health().metrics,
        requests_total: 10,
        adopted_total: 6,
        passthrough_total: 4,
        adopted_saved_tokens_total: 3500,
      },
      roi: {
        ...makeR3Health().roi,
        requests: 10,
        received_requests: 10,
        completed_requests: 10,
        successful_requests: 10,
        adopted_requests: 6,
        passthrough_requests: 4,
        adopted_saved_tokens: 3500,
        net_saved_usd: 0.0104,
      },
    });

    const newerLogsPayload = makeLogsFromHealth(newerHealth, [newerLog]);
    const delayedOlderLogsPayload = makeLogsFromHealth(olderHealth, [olderLog]);

    let logsCallCount = 0;
    let resolveDelayedStaleLogs!: (res: Response) => void;

    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        return Promise.resolve(
          new Response(JSON.stringify(newerHealth), {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          }),
        );
      }
      if (url.includes('/api/logs')) {
        logsCallCount += 1;
        if (logsCallCount === 1) {
          return Promise.resolve(
            new Response(JSON.stringify(newerLogsPayload), {
              status: 200,
              headers: { 'Content-Type': 'application/json' },
            }),
          );
        }
        // Second /api/logs simulates an out-of-order delayed older server snapshot (server_time_unix=1700000100 < 1700000300)
        // resolving at a LATER wall-clock time locally.
        return new Promise<Response>((resolve) => {
          resolveDelayedStaleLogs = resolve;
        });
      }
      return Promise.resolve(new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } }));
    });

    render(<App initialTab="proxy" />);

    const kpiStrip = await screen.findByTestId('proxy-kpi-strip');
    const stream = await screen.findByTestId('live-request-stream');

    await waitFor(() => {
      expect(within(kpiStrip).getByText('12,800')).toBeInTheDocument();
      expect(within(kpiStrip).getByText('$0.038')).toBeInTheDocument();
      expect(within(stream).getByText('Claude Code Newer')).toBeInTheDocument();
    });

    // Trigger a refresh that returns the delayed older server snapshot
    fireEvent.click(within(stream).getByRole('button', { name: '刷新日志' }));
    await waitFor(() => {
      expect(logsCallCount).toBe(2);
    });

    // Resolve the stale snapshot with a strictly newer local Date.now() timestamp
    const laterNow = Date.now() + 60_000;
    const nowSpy = vi.spyOn(Date, 'now').mockReturnValue(laterNow);
    await act(async () => {
      resolveDelayedStaleLogs(
        new Response(JSON.stringify(delayedOlderLogsPayload), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      );
      await Promise.resolve();
      await Promise.resolve();
    });
    nowSpy.mockRestore();

    // RuntimeContext must reject the stale snapshot, so BOTH KPI metrics AND LiveRequestList logs stay on the newer data!
    expect(within(kpiStrip).getByText('12,800')).toBeInTheDocument();
    expect(within(kpiStrip).getByText('$0.038')).toBeInTheDocument();
    expect(within(kpiStrip).queryByText('3,500')).not.toBeInTheDocument();
    expect(within(stream).getByText('Claude Code Newer')).toBeInTheDocument();
    expect(within(stream).queryByText('Stale Old Client')).not.toBeInTheDocument();
  });

  it('A-P2-05: Dry-Run Inspector renders potential_gross/net_saved_usd when priced, N/A when unpriced, and marks realized savings as $0.00 (Dry-Run 未改写)', () => {
    const pricedDryRun: ProxyLog = {
      id: 'dry-priced-1',
      timestamp: '2026-12-13 15:10:00',
      protocol: 'anthropic',
      client_name: 'Claude Code',
      upstream_model: 'claude-sonnet-4',
      dialect: 'babel',
      mode: 'dry_run',
      decision: 'dry_run_would_adopt',
      reason_code: 'dry_run',
      reason_label: 'Dry-Run 观察模式',
      role: 'system',
      original: 'Long original text',
      compiled: 'Candidate text',
      ratio: '-25.0%',
      cache_hit: false,
      redacted: false,
      metering: {
        original_tokens: 8000,
        sent_tokens: 8000,
        candidate_tokens: 6000,
        saved_tokens: 2000,
        compiler_input_tokens: 400,
        compiler_output_tokens: 120,
        validator_input_tokens: 0,
        validator_output_tokens: 0,
        precision: 'exact',
        pricing_available: true,
        gross_saved_usd: 0,
        compiler_cost_usd: 0.0008,
        validator_cost_usd: 0,
        net_saved_usd: 0,
        potential_gross_saved_usd: 0.006,
        potential_net_saved_usd: 0.0052,
      },
    };

    const { rerender } = render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={pricedDryRun} onClose={() => {}} />
      </ToastProvider>,
    );

    const drawer = screen.getByTestId('request-inspector-drawer');
    fireEvent.click(within(drawer).getByRole('tab', { name: '计量详情' }));

    // Priced Dry-Run displays potential gross/net USD (NOT realized $0.0000!) plus explicit realized $0.00 notice
    expect(within(drawer).getByTestId('inspector-gross-saved-usd')).toHaveTextContent('$0.0060');
    expect(within(drawer).getByTestId('inspector-net-saved-usd')).toHaveTextContent('$0.0052');
    expect(within(drawer).getByTestId('inspector-dry-run-realized-cost')).toHaveTextContent(
      '实际已实现节省：$0.00（Dry-Run 未改写）',
    );

    // Unpriced Dry-Run displays N/A instead of $0.00 for potential gross/net USD
    const unpricedDryRun: ProxyLog = {
      ...pricedDryRun,
      id: 'dry-unpriced-2',
      metering: {
        ...pricedDryRun.metering!,
        pricing_available: false,
        potential_gross_saved_usd: null,
        potential_net_saved_usd: null,
        gross_saved_usd: 0,
        net_saved_usd: 0,
      },
    };

    rerender(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={unpricedDryRun} onClose={() => {}} />
      </ToastProvider>,
    );
    fireEvent.click(within(drawer).getByRole('tab', { name: '计量详情' }));

    expect(within(drawer).getByTestId('inspector-gross-saved-usd')).toHaveTextContent('N/A');
    expect(within(drawer).getByTestId('inspector-net-saved-usd')).toHaveTextContent('N/A');
    expect(within(drawer).getByTestId('inspector-dry-run-realized-cost')).toHaveTextContent(
      '实际已实现节省：$0.00（Dry-Run 未改写）',
    );
  });

  it('A-P1-04: Request Inspector distinguishes schema_structural_guards, renders multi-attempt repair trail, and marks failed billable LLM stages red', () => {
    const r3EvidenceRecord: ProxyLog = {
      id: 'evidence-r3-1',
      timestamp: '2026-12-13 15:12:00',
      protocol: 'openai',
      client_name: 'Codex CLI',
      upstream_model: 'gpt-4o',
      dialect: 'babel',
      decision: 'adopted',
      reason_code: 'adopted_llm',
      reason_label: '语义编译已采用',
      validation_method: 'schema_structural_guards',
      role: 'system',
      original: 'Original prompt with literal foo_bar_42',
      compiled: 'Compiled prompt with literal foo_bar_42',
      ratio: '-30.0%',
      cache_hit: false,
      redacted: false,
      stages: [
        {
          name: 'schema_validate',
          label: '工具 Schema 校验',
          executed: true,
          status: 'passed',
          duration_ms: 0.35,
          method: 'schema_structural_guards',
          detail: '工具 Schema 裁剪结构保护通过（未运行文本字面量/语义审计）',
        },
        {
          name: 'validate',
          label: '字面量与约束校验',
          executed: true,
          status: 'passed',
          duration_ms: 4.8,
          method: 'local_guards',
          final_disposition: 'adopted_after_repair',
          detail: '自动字面量修复后通过二次校验',
          attempts: [
            {
              attempt: 1,
              method: 'local_guards',
              status: 'failed',
              duration_ms: 1.4,
              detail: '首次校验发现缺失字面量',
              issues: ['缺失字面量 foo_bar_42'],
            },
            {
              attempt: 1,
              method: 'literal_repair',
              status: 'repaired',
              duration_ms: 2.1,
              detail: '自动恢复字面量 foo_bar_42',
            },
            {
              attempt: 2,
              method: 'local_guards',
              status: 'passed',
              duration_ms: 1.3,
              detail: '二次校验通过',
            },
          ],
        },
        {
          name: 'llm_compile',
          label: '语义模型编译',
          executed: true,
          status: 'failed',
          duration_ms: 420,
          method: 'deepseek-chat',
          detail: '上游编译生成截断 (finish_reason=length)，虽产生计费 Token 仍判定失败',
        },
      ],
      metering: {
        original_tokens: 4000,
        sent_tokens: 2800,
        saved_tokens: 1200,
        compiler_input_tokens: 900,
        compiler_output_tokens: 120,
        validator_input_tokens: 0,
        validator_output_tokens: 0,
        precision: 'exact',
        pricing_available: true,
        gross_saved_usd: 0.0036,
        compiler_cost_usd: 0.0002,
        validator_cost_usd: 0,
        net_saved_usd: 0.0034,
      },
    };

    render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={r3EvidenceRecord} onClose={() => {}} />
      </ToastProvider>,
    );

    const drawer = screen.getByTestId('request-inspector-drawer');
    const checklist = within(drawer).getByTestId('inspector-stage-checklist');

    // Case A: schema_structural_guards rendered distinctly as "工具 Schema 结构保护" (NOT "本地保护器")
    const schemaRow = checklist.querySelector('[data-stage-name="schema_validate"]');
    expect(schemaRow).toHaveAttribute('data-stage-method', 'schema_structural_guards');
    expect(schemaRow).toHaveTextContent('工具 Schema 结构保护');
    expect(schemaRow).not.toHaveTextContent('本地保护器');

    // Case B: multi-attempt trail + adopted_after_repair + passed final status (NOT sticky failed)
    const validateRow = checklist.querySelector('[data-stage-name="validate"]');
    expect(validateRow).toHaveAttribute('data-stage-status', 'passed');
    expect(validateRow).toHaveTextContent('已通过');
    expect(validateRow).toHaveTextContent('尝试 #1 未通过 → 自动字面量修复 → 尝试 #2 通过');
    expect(validateRow).toHaveTextContent('修复后采用');

    // Case C: billable failed LLM stage rendered honestly as failed ("失败") with measured duration
    const llmRow = checklist.querySelector('[data-stage-name="llm_compile"]');
    expect(llmRow).toHaveAttribute('data-stage-status', 'failed');
    expect(llmRow).toHaveTextContent('失败');
    expect(llmRow).toHaveTextContent('420 ms');

    // Pipeline tab renders full attempt details & issues
    fireEvent.click(within(drawer).getByRole('tab', { name: '处理过程' }));
    const attemptsList = within(drawer).getByTestId('stage-attempts-list');
    expect(attemptsList).toHaveTextContent('尝试 #1 未通过');
    expect(attemptsList).toHaveTextContent('缺失字面量 foo_bar_42');
    expect(attemptsList).toHaveTextContent('自动字面量修复');
    expect(attemptsList).toHaveTextContent('尝试 #2 通过');
  });

  it('A-P2-01: Insights Breakdown renders explicit unattributed operating cost reconciliation in both client and model views', async () => {
    const series: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700086400,
      points: [
        {
          t: 1700000000,
          proxy_orig: 50000,
          proxy_saved: 15000,
          compile_orig: 0,
          compile_saved: 0,
          dry_run_orig: 0,
          dry_run_saved: 0,
          events: 10,
        },
      ],
      totals: {
        orig_tokens: 50000,
        saved_tokens: 15000,
        ratio_pct: 30,
        proxy_saved: 15000,
        compile_saved: 0,
        dry_run_orig: 0,
        dry_run_saved: 0,
        events: 10,
      },
      note: '',
      net_savings: {
        original_estimated_cost_usd: 30.0,
        proxy_gross_saved_usd: 11.0,
        compiler_cost_usd: 2.5,
        validator_cost_usd: 0.5,
        total_operating_cost_usd: 3.0,
        net_saved_usd: 8.0,
        net_cost_reduction_pct: 26.7,
        compiler_cost_ratio_pct: 27.3,
        upstream_cache_saved_usd: 0,
        metering_precision: 'exact',
        pricing_snapshot_applied: true,
        pricing_configured: true,
        currency: 'USD',
      },
      breakdowns: {
        unattributed_operating_cost_usd: 2.0,
        by_client: [
          {
            key: 'Claude Code',
            requests: 6,
            adopted_requests: 5,
            orig_tokens: 30000,
            saved_tokens: 10000,
            savings_rate_pct: 33.3,
            net_saved_usd: 6.5,
          },
          {
            key: 'Codex CLI',
            requests: 4,
            adopted_requests: 3,
            orig_tokens: 20000,
            saved_tokens: 5000,
            savings_rate_pct: 25.0,
            net_saved_usd: 3.5,
          },
        ],
        by_upstream_model: [
          {
            key: 'claude-sonnet-4',
            requests: 10,
            adopted_requests: 8,
            orig_tokens: 50000,
            saved_tokens: 15000,
            savings_rate_pct: 30.0,
            gross_saved_usd: 11.0,
            compiler_cost_usd: 0.8,
            validator_cost_usd: 0.2,
            net_saved_usd: 10.0,
          },
        ],
      },
    };

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(series);

    render(<InsightsPage health={makeR3Health()} authRevision={0} />);

    const panel = await screen.findByTestId('savings-breakdown-panel');
    const clientReconcile = await within(panel).findByTestId('unattributed-cost-reconciliation');
    expect(clientReconcile).toHaveTextContent('未归属异步/失败开销');
    expect(clientReconcile).toHaveTextContent('-$2.0000');
    expect(clientReconcile).toHaveTextContent('分组净节省之和 ($10.0000) − 未归属开销 ($2.0000) = 总净节省');
    expect(clientReconcile).toHaveTextContent('$8.0000');

    // Switch to model breakdown -> reconciliation row also reconciles $10 - $2 = $8
    fireEvent.click(within(panel).getByRole('button', { name: '按上游模型' }));
    const modelReconcile = within(panel).getByTestId('unattributed-cost-reconciliation');
    expect(modelReconcile).toHaveTextContent('未归属异步/失败开销');
    expect(modelReconcile).toHaveTextContent('-$2.0000');
    expect(modelReconcile).toHaveTextContent('分组净节省之和 ($10.0000) − 未归属开销 ($2.0000) = 总净节省');
    expect(modelReconcile).toHaveTextContent('$8.0000');
  });

  it('A-P2-03: PersistenceHealthBanner clearly separates read (load_error) vs write (write_error) store failures', () => {
    const readOnlyFailure: PersistenceHealth = {
      status: 'degraded',
      last_success_at: '14:00:00',
      failed_reads: 1,
      failed_writes: 0,
      load_error: 'audit_history: invalid JSON at byte 42',
      pending_events: 0,
      stores: {
        audit_history: {
          status: 'degraded',
          load_error: 'invalid JSON at byte 42',
          failed_reads: 1,
          failed_writes: 0,
        },
        ledger: {
          status: 'ok',
          failed_reads: 0,
          failed_writes: 0,
        },
      },
    };

    const { rerender } = render(<PersistenceHealthBanner persistenceHealth={readOnlyFailure} />);

    const banner = screen.getByTestId('persistence-health-banner');
    expect(banner).toHaveAttribute('data-read-error', 'true');
    expect(banner).toHaveAttribute('data-write-error', 'false');
    expect(banner).toHaveTextContent('历史数据加载失败（读取异常）');
    expect(banner).toHaveTextContent('读取失败 1 次');
    expect(within(banner).getByTestId('persistence-load-error')).toHaveTextContent('audit_history: invalid JSON at byte 42');
    expect(within(banner).queryByTestId('persistence-write-error')).not.toBeInTheDocument();
    const storeChips = within(banner).getByTestId('persistence-store-errors');
    expect(storeChips).toHaveTextContent('审计历史');
    expect(storeChips).toHaveTextContent('读取失败: invalid JSON at byte 42');

    // Simultaneous read + write failures across different stores
    const bothFailures: PersistenceHealth = {
      status: 'error',
      last_success_at: '14:00:00',
      failed_reads: 1,
      failed_writes: 2,
      load_error: 'audit_history: corrupt header',
      write_error: 'ledger: disk full',
      pending_events: 9,
      stores: {
        audit_history: {
          status: 'degraded',
          load_error: 'corrupt header',
          failed_reads: 1,
          failed_writes: 0,
        },
        ledger: {
          status: 'error',
          write_error: 'disk full',
          failed_reads: 0,
          failed_writes: 2,
        },
      },
    };

    rerender(<PersistenceHealthBanner persistenceHealth={bothFailures} />);
    const errorBanner = screen.getByTestId('persistence-health-banner');
    expect(errorBanner).toHaveAttribute('data-read-error', 'true');
    expect(errorBanner).toHaveAttribute('data-write-error', 'true');
    expect(errorBanner).toHaveTextContent('历史读取与写入均出现异常');
    expect(within(errorBanner).getByTestId('persistence-load-error')).toHaveTextContent('audit_history: corrupt header');
    expect(within(errorBanner).getByTestId('persistence-write-error')).toHaveTextContent('ledger: disk full');
    expect(within(errorBanner).getByTestId('persistence-store-errors')).toHaveTextContent('成本账本');
    expect(within(errorBanner).getByTestId('persistence-store-errors')).toHaveTextContent('写入失败: disk full');
  });

  it('A-P2-11: renders dedicated labels & tones for new reason codes and never misclassifies 429 as circuit_open', () => {
    // Fallback inference must NOT misclassify 429 ("未熔断") as circuit_open
    expect(
      inferReasonCode({
        reason: '编译触发 429 限流（AIMD 已降并发退避，未熔断）',
        decision: 'kept_original',
      }),
    ).toBe('rate_limited');
    expect(inferReasonCode({ reason: '熔断器 OPEN，已直通原文' })).toBe('circuit_open');

    const expected: Array<{ code: string; label: string; tone: string }> = [
      { code: 'rate_limited', label: '编译触发限流', tone: 'warn' },
      { code: 'compiler_error', label: '编译请求失败', tone: 'error' },
      { code: 'warmup_cooldown', label: '预热冷却中', tone: 'neutral' },
      { code: 'warmup_queue_full', label: '预热队列已满', tone: 'warn' },
      { code: 'audit_format_error', label: '审计格式异常', tone: 'degraded' },
      { code: 'circuit_open', label: '熔断保护直通', tone: 'degraded' },
    ];

    for (const item of expected) {
      const info = explainReason({ reason_code: item.code });
      expect(info.label).toBe(item.label);
      expect(info.tone).toBe(item.tone);
    }

    render(
      <WhyNotCompressedPanel
        items={expected.map((e, idx) => ({
          code: e.code,
          label: '',
          count: 10 - idx,
          share_pct: 20 - idx * 2,
          orig_tokens: 1000,
        }))}
      />,
    );

    const panel = screen.getByTestId('why-not-compressed-panel');
    for (const item of expected) {
      expect(within(panel).getByText(item.label)).toBeInTheDocument();
    }
  });

  it('A-P2-12: ProxyPage displays distinct session lifecycle counts without equating completed counts to entry requests_total', async () => {
    const base = makeR3Health();
    const health = makeR3Health({
      metrics: {
        ...base.metrics,
        requests_total: 15,
        adopted_total: 6,
        passthrough_total: 4,
      },
      session_roi: {
        ...base.roi,
        scope: 'session',
        requests: 10,
        received_requests: 15,
        completed_requests: 10,
        successful_requests: 8,
        metered_requests: 10,
        adopted_requests: 6,
        passthrough_requests: 4,
        dry_run_requests: 3,
        failed_requests: 2,
      },
    });
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsFromHealth(health));

    render(
      <ToastProvider>
        <ProxyPage health={health} authRevision={0} />
      </ToastProvider>,
    );

    const kpiStrip = await screen.findByTestId('proxy-kpi-strip');
    expect(within(kpiStrip).getByText('完成请求 10 · 透传 4')).toBeInTheDocument();
    const lifecycle = within(kpiStrip).getByTestId('session-lifecycle-counts');
    expect(lifecycle).toHaveTextContent('入口接收 15 · 完成 10 · 成功 8 · 采用 6 · Dry-Run 3 · 异常 2');
  });
});
