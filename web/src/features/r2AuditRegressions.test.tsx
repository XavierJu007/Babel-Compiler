import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, clearBabelAuthToken } from '../api/client';
import type {
  DryRunLabResponse,
  HealthResponse,
  ProxyLog,
  ProxyLogsResponse,
  SavingsSeries,
} from '../api/types';
import App from '../App';
import { ToastProvider } from '../components/ui/ToastProvider';
import RequestInspectorDrawer from '../shared/components/RequestInspectorDrawer';
import InsightsPage from './insights/InsightsPage';
import DryRunLabPanel from './proxy/components/DryRunLabPanel';
import ProxyDiagnosticsPanel from './proxy/components/ProxyDiagnosticsPanel';
import ProxyPage from './proxy/ProxyPage';

function makeBaseHealth(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.2.0',
    server_time_unix: 1700000100,
    compiler_status: 'ready',
    proxy_mode: 'active',
    policy_mode: 'active',
    experiment_state: 'idle',
    strategy_preset: 'balanced',
    configured_preset: 'balanced',
    policy_revision: 3,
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
      tool_result_distill: 'off',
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
      compile_ms_p50: 140,
      compile_ms_p95: 220,
      compile_ms_max: 240,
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
      adopted_requests: 6,
      passthrough_requests: 4,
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
    redact_enabled: true,
    circuit: h.circuit,
    concurrency: h.concurrency,
    adaptive_concurrency: h.adaptive_concurrency,
    proxy_speed: h.proxy_speed,
    metrics: h.metrics,
    roi: h.roi,
    session_roi: h.session_roi,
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

describe('Round 2 Audit Remediation Regressions (v2.2)', () => {
  beforeEach(() => {
    localStorage.clear();
    clearBabelAuthToken();
    vi.restoreAllMocks();
  });

  it('P1-02 online freshness: pausing log polling never freezes live KPI metrics when /healthz refreshes', async () => {
    let currentHealth = makeBaseHealth();
    const initialLogs = makeLogsFromHealth(currentHealth);

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        return new Response(JSON.stringify(currentHealth), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.includes('/api/logs')) {
        return new Response(JSON.stringify(initialLogs), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
    });

    render(<App initialTab="proxy" />);

    const kpiStrip = await screen.findByTestId('proxy-kpi-strip');
    expect(within(kpiStrip).getByText('3,500')).toBeInTheDocument();
    expect(within(kpiStrip).getByText(/请求 10/)).toBeInTheDocument();

    // Pause live log polling so snapshot freezes at requests_total=10
    fireEvent.click(screen.getByRole('button', { name: '暂停' }));
    expect(screen.getByRole('button', { name: '恢复' })).toHaveAttribute('aria-pressed', 'true');

    // /healthz returns fresher metrics while logs snapshot remains frozen
    currentHealth = makeBaseHealth({
      server_time_unix: 1700000200,
      metrics: {
        ...currentHealth.metrics,
        requests_total: 42,
        adopted_total: 30,
        passthrough_total: 12,
        adopted_saved_tokens_total: 12800,
      },
      roi: {
        ...currentHealth.roi,
        requests: 42,
        adopted_requests: 30,
        passthrough_requests: 12,
        adopted_saved_tokens: 12800,
        net_saved_usd: 0.038,
      },
    });

    await act(async () => {
      window.dispatchEvent(new CustomEvent('babel:health-refresh'));
    });

    await waitFor(() => {
      expect(within(kpiStrip).getByText('12,800')).toBeInTheDocument();
      expect(within(kpiStrip).getByText(/请求 42/)).toBeInTheDocument();
    });
  });

  it('R2-P1-03 & R2-P2-06: DryRunLabPanel differentiates stop (passthrough) vs enable_compression (active) and renders strategy comparability', async () => {
    const runningLab: DryRunLabResponse = {
      active: true,
      proxy_mode: 'dry_run',
      experiment_state: 'running',
      active_preset: 'local_only',
      session_id: 'dry-r2',
      started_at: '2026-12-13T10:00:00Z',
      elapsed_sec: 3600,
      observed_requests: 50,
      would_adopt_requests: 32,
      total_orig_tokens: 100000,
      potential_saved_tokens: 24800,
      potential_savings_rate_pct: 24.8,
      estimated_compiler_cost_usd: 0.04,
      estimated_net_saved_usd: 0.26,
      strategy_comparison: [
        {
          strategy: 'local_only',
          label: '本地压缩',
          potential_saved_tokens: 12400,
          potential_savings_rate_pct: 12.4,
          estimated_overhead: 'low',
          estimated_compiler_cost_usd: 0,
          basis: 'measured_local',
          comparability: 'partial_measured',
          source_label: '观察到的本地缩减',
        },
        {
          strategy: 'balanced',
          label: '平衡模式',
          potential_saved_tokens: 24800,
          potential_savings_rate_pct: 24.8,
          estimated_overhead: 'medium',
          estimated_compiler_cost_usd: 0.04,
          basis: 'measured_dry_run',
          comparability: 'measured',
          source_label: 'Dry-Run 实测',
          effective_preset: 'local_only',
        },
        {
          strategy: 'deep',
          label: '深度压缩',
          potential_saved_tokens: 36200,
          potential_savings_rate_pct: 36.2,
          estimated_overhead: 'high',
          estimated_compiler_cost_usd: 0.09,
          basis: 'projected_deep_estimate',
          comparability: 'projected',
          source_label: '启发式外推',
        },
      ],
      recent_samples: [],
    };

    vi.spyOn(apiClient, 'getDryRunLab').mockResolvedValue(runningLab);
    const mutateSpy = vi
      .spyOn(apiClient, 'mutateDryRunLab')
      .mockResolvedValueOnce({
        status: 'ok',
        lab: {
          ...runningLab,
          active: false,
          proxy_mode: 'passthrough',
          experiment_state: 'completed',
        },
        proxy_speed: { ...makeBaseHealth().proxy_speed, dry_run: false, proxy_mode: 'passthrough' },
      })
      .mockResolvedValueOnce({
        status: 'ok',
        lab: {
          ...runningLab,
          active: false,
          proxy_mode: 'active',
          experiment_state: 'completed',
        },
        proxy_speed: { ...makeBaseHealth().proxy_speed, dry_run: false, proxy_mode: 'active' },
      });

    render(
      <ToastProvider>
        <DryRunLabPanel authRevision={0} />
      </ToastProvider>,
    );

    const panel = await screen.findByTestId('dry-run-lab-panel');
    expect(within(panel).getByTestId('dry-run-proxy-mode')).toHaveTextContent('代理模式：Dry-Run 观察');
    expect(within(panel).getByTestId('dry-run-experiment-state')).toHaveTextContent('实验状态：进行中');

    // R2-P2-06: data source, comparability badges, middle row active-preset label, projected visual cue
    expect(within(panel).getByText('当前策略（仅本地压缩）')).toBeInTheDocument();
    expect(within(panel).getByText('观察到的本地缩减')).toBeInTheDocument();
    expect(within(panel).getByText('Dry-Run 实测')).toBeInTheDocument();
    expect(within(panel).getByText('启发式外推')).toBeInTheDocument();
    expect(within(panel).getByText('部分实测')).toBeInTheDocument();
    expect(within(panel).getByText('实测')).toBeInTheDocument();
    expect(within(panel).getByText('启发式外推 · 预测')).toBeInTheDocument();
    expect(within(panel).getByText('~36.2%')).toBeInTheDocument();

    // R2-P1-03: Click "结束实验（保持透传）" -> action: 'stop' -> switches to passthrough + completed
    fireEvent.click(within(panel).getByRole('button', { name: '结束实验（保持透传）' }));
    await waitFor(() => {
      expect(mutateSpy).toHaveBeenNthCalledWith(1, { action: 'stop' });
      expect(within(panel).getByTestId('dry-run-proxy-mode')).toHaveTextContent('代理模式：仅透传');
      expect(within(panel).getByTestId('dry-run-experiment-state')).toHaveTextContent('实验状态：已完成');
    });
    expect(screen.getByText(/已切换为仅透传/)).toBeInTheDocument();

    // From passthrough, user can explicitly click "启用实时压缩" -> action: 'enable_compression' -> active
    fireEvent.click(within(panel).getByRole('button', { name: '启用实时压缩' }));
    await waitFor(() => {
      expect(mutateSpy).toHaveBeenNthCalledWith(2, { action: 'enable_compression' });
      expect(within(panel).getByTestId('dry-run-proxy-mode')).toHaveTextContent('代理模式：实时压缩');
    });
  });

  it('R2-P2-07, R2-P1-05, R2-P2-03 & R2-P2-05: Inspector renders honest Dry-Run wording, real StageObservations, block reasons, and MeteringQuality', () => {
    const dryRunRecord: ProxyLog = {
      id: 'dry-log-1',
      timestamp: '2026-12-13 14:20:00',
      protocol: 'anthropic',
      client_name: 'Claude Code',
      upstream_model: 'claude-sonnet-4',
      dialect: 'babel',
      mode: 'dry_run',
      decision: 'dry_run_would_adopt',
      reason_code: 'dry_run',
      reason_label: 'Dry-Run 观察模式',
      role: 'system',
      original: 'Long prompt original text',
      compiled: 'Short candidate text',
      ratio: '-25.0%',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 14,
      upstream_status: 200,
      block_reasons: [
        { role: 'system', strategy: 'local_fast', reason_code: 'dry_run', reason_label: 'Dry-Run 候选测算', validation_method: 'local_guards' },
        { role: 'user', strategy: 'passthrough', reason_code: 'too_short', reason_label: '短文本透传' },
      ],
      stages: [
        {
          name: 'extract',
          label: '提取文本块',
          executed: true,
          status: 'passed',
          duration_ms: 0.42,
          method: 'anthropic_adapter',
          evidence: ['提取 2 个消息块'],
        },
        {
          name: 'local_compress',
          label: '本地确定性压缩',
          executed: true,
          status: 'passed',
          duration_ms: 1.26,
          method: 'local_fast',
          evidence: ['缩减 JSON 冗余字段 2,000 tok'],
        },
        {
          name: 'llm_compile',
          label: '语义模型编译',
          executed: false,
          status: 'skipped',
          duration_ms: 0,
          detail: '本地快速路径已满足，未调用编译模型',
        },
        {
          name: 'validate_semantic',
          label: 'LLM 语义审计',
          executed: false,
          status: 'not_applicable',
          duration_ms: 0,
          detail: '无 LLM 改写，语义审计不适用',
        },
        {
          name: 'cache_validate',
          label: '缓存校验状态',
          executed: true,
          status: 'reused_validation',
          duration_ms: 0,
          method: 'blind_validation',
          detail: '复用上次已验证缓存结果',
        },
      ],
      metering: {
        original_tokens: 8000,
        sent_tokens: 8000,
        candidate_tokens: 6000,
        saved_tokens: 2000,
        upstream_prompt_tokens: 8012,
        compiler_input_tokens: 0,
        compiler_output_tokens: 0,
        validator_input_tokens: 0,
        validator_output_tokens: 0,
        precision: 'mixed',
        metering_quality: {
          original: 'tokenizer',
          sent: 'provider',
          savings: 'estimated',
          pricing: 'profile_estimate',
        },
        gross_saved_usd: 0.006,
        compiler_cost_usd: 0,
        validator_cost_usd: 0,
        net_saved_usd: 0.006,
      },
    };

    render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={dryRunRecord} onClose={() => {}} />
      </ToastProvider>,
    );

    const drawer = screen.getByTestId('request-inspector-drawer');
    const hero = within(drawer).getByTestId('inspector-dry-run-hero');

    // R2-P2-07: Must show Dry-Run passthrough + actual sent + candidate + potential savings; NEVER "节省 2,000 Token"
    expect(hero).toHaveTextContent('Dry-Run · 原文已透传');
    expect(hero).toHaveTextContent('实际发送：8,000 → 8,000 Token');
    expect(hero).toHaveTextContent('候选测算：8,000 → 6,000 Token');
    expect(hero).toHaveTextContent('潜在可省 2,000 Token · 25.0%');
    expect(hero.textContent).not.toMatch(/(?<!潜在可)节省 2,000 Token/);

    // R2-P1-05: Real StageObservation statuses & timings (unexecuted semantic validation is NOT passed!)
    const checklist = within(drawer).getByTestId('inspector-stage-checklist');
    const semanticRow = checklist.querySelector('[data-stage-name="validate_semantic"]');
    expect(semanticRow).toHaveAttribute('data-stage-status', 'not_applicable');
    expect(semanticRow).toHaveTextContent('不适用');
    expect(semanticRow).toHaveTextContent('—');

    const reusedRow = checklist.querySelector('[data-stage-name="cache_validate"]');
    expect(reusedRow).toHaveAttribute('data-stage-status', 'reused_validation');
    expect(reusedRow).toHaveTextContent('复用缓存校验');

    expect(checklist).toHaveTextContent('0.42 ms');
    expect(checklist).toHaveTextContent('1.26 ms');

    // R2-P2-05: Block reasons summary
    const blockReasons = within(drawer).getByTestId('inspector-block-reasons');
    expect(blockReasons).toHaveTextContent('Dry-Run 候选测算');
    expect(blockReasons).toHaveTextContent('短文本透传');

    // Pipeline tab shows localized method & evidence bullets (UI-7)
    fireEvent.click(within(drawer).getByRole('tab', { name: '处理过程' }));
    expect(within(drawer).getByText('缩减 JSON 冗余字段 2,000 tok')).toBeInTheDocument();
    expect(within(drawer).getAllByText('本地无损快路径').length).toBeGreaterThanOrEqual(1);
    expect(checklist.querySelector('[data-stage-method="local_fast"]')).not.toBeNull();

    // Metering tab shows Dry-Run wording + MeteringQuality breakdown
    fireEvent.click(within(drawer).getByRole('tab', { name: '计量详情' }));
    expect(within(drawer).getByText('潜在可省（未压缩）')).toBeInTheDocument();
    expect(within(drawer).getByText('8,012 tok')).toBeInTheDocument();
    const mqBox = within(drawer).getByTestId('inspector-metering-quality');
    expect(mqBox).toHaveTextContent('Tokenizer 分词');
    expect(mqBox).toHaveTextContent('上游实报');
    expect(mqBox).toHaveTextContent('反事实估算');
    expect(mqBox).toHaveTextContent('方案默认费率估算');
  });

  it('R2-P1-06: ProxyDiagnosticsPanel renders graded partial vs passed proxy chain probes with per-stage rows', async () => {
    const testProxySpy = vi
      .spyOn(apiClient, 'testProxy')
      .mockResolvedValueOnce({
        ok: false,
        status: 'partial',
        test_kind: 'proxy',
        protocol: 'anthropic',
        upstream_configured: true,
        upstream_forwarded: false,
        target_url: 'https://api.anthropic.com',
        decision: 'local_fast',
        reason_code: 'adopted_local',
        reason_label: '本地压缩',
        original_tokens: 300,
        compiled_tokens: 210,
        saved_tokens: 90,
        savings_pct: 30.0,
        latency_ms: 4,
        detail: '本地策略检查通过，尚未完成上游端到端验证',
        probe_stages: [
          { name: 'upstream_config', label: '上游配置格式', status: 'passed', duration_ms: 0.2, detail: 'https://api.anthropic.com' },
          { name: 'local_compression', label: '本地压缩策略', status: 'passed', duration_ms: 1.4, detail: '本地压缩 -30%' },
          { name: 'local_validation', label: '本地验证', status: 'passed', duration_ms: 0.3, detail: '字面量/数值守卫通过' },
          { name: 'compiler_call', label: '编译模型调用', status: 'not_tested', duration_ms: 0, detail: '本地路径未调用编译模型' },
          { name: 'live_upstream_request', label: '实际上游请求', status: 'not_tested', duration_ms: 0, detail: '未提供一次性上游 Key' },
        ],
      })
      .mockResolvedValueOnce({
        ok: true,
        status: 'passed',
        test_kind: 'proxy',
        protocol: 'anthropic',
        upstream_configured: true,
        upstream_forwarded: true,
        upstream_status: 200,
        target_url: 'https://api.anthropic.com',
        decision: 'adopted',
        reason_code: 'adopted_local',
        reason_label: '完整链路通过',
        original_tokens: 300,
        compiled_tokens: 210,
        saved_tokens: 90,
        savings_pct: 30.0,
        latency_ms: 145,
        detail: '完整代理链路端到端验证通过',
        probe_stages: [
          { name: 'upstream_config', label: '上游配置格式', status: 'passed', duration_ms: 0.2 },
          { name: 'local_compression', label: '本地压缩策略', status: 'passed', duration_ms: 1.1 },
          { name: 'local_validation', label: '本地验证', status: 'passed', duration_ms: 0.3 },
          { name: 'compiler_call', label: '编译模型调用', status: 'skipped', duration_ms: 0 },
          { name: 'live_upstream_request', label: '实际上游请求', status: 'passed', duration_ms: 140, detail: 'HTTP 200' },
        ],
      });

    render(
      <ToastProvider>
        <ProxyDiagnosticsPanel defaultProtocol="anthropic" />
      </ToastProvider>,
    );

    // Run without upstream key -> partial (amber)
    fireEvent.click(screen.getByRole('button', { name: '测试完整代理链路' }));
    const partialRes = await screen.findByTestId('decoupled-test-result');
    expect(partialRes).toHaveAttribute('data-probe-status', 'partial');
    expect(partialRes).toHaveTextContent('部分验证通过 · 尚未完成上游端到端验证');
    expect(partialRes).not.toHaveTextContent('完整代理链路验证通过');

    const stagesBox = within(partialRes).getByTestId('proxy-probe-stages');
    expect(stagesBox).toHaveTextContent('上游配置格式');
    expect(stagesBox).toHaveTextContent('本地压缩策略');
    expect(stagesBox).toHaveTextContent('本地验证');
    expect(stagesBox).toHaveTextContent('编译模型调用');
    expect(stagesBox).toHaveTextContent('实际上游请求');
    expect(within(stagesBox).getAllByText('未执行')).toHaveLength(2);

    // Supply transient key and re-run -> passed (green)
    fireEvent.change(screen.getByLabelText('一次性上游测试 API Key（仅内存）'), {
      target: { value: 'sk-ant-test-key' },
    });
    fireEvent.click(screen.getByRole('button', { name: '测试完整代理链路' }));
    await waitFor(() => {
      expect(testProxySpy).toHaveBeenCalledTimes(2);
      const passedRes = screen.getByTestId('decoupled-test-result');
      expect(passedRes).toHaveAttribute('data-probe-status', 'passed');
      expect(passedRes).toHaveTextContent('完整验证通过');
    });
  });

  it('R2-P2-04: ProxyPage strictly binds all KPI cards to Session scope by default and switches atomically to Ledger scope', async () => {
    const base = makeBaseHealth();
    const sessionRoi = {
      ...base.roi,
      scope: 'session',
      requests: 2,
      adopted_requests: 1,
      passthrough_requests: 1,
      adopted_saved_tokens: 400,
      proxy_full_orig_tokens: 4000,
      proxy_full_sent_tokens: 3600,
      full_traffic_savings_rate_pct: 10.0,
      hit_only_compression_rate_pct: 20.0,
      net_saved_usd: 0.0012,
      pricing_configured: true,
    };
    const ledgerRoi = {
      ...base.roi,
      scope: 'ledger',
      requests: 500,
      adopted_requests: 380,
      passthrough_requests: 120,
      adopted_saved_tokens: 250000,
      proxy_full_orig_tokens: 769230,
      proxy_full_sent_tokens: 519230,
      full_traffic_savings_rate_pct: 32.5,
      hit_only_compression_rate_pct: 41.0,
      net_saved_usd: 4.5,
      pricing_configured: true,
    };
    const health = makeBaseHealth({
      metrics: { ...base.metrics, requests_total: 2, adopted_total: 1, passthrough_total: 1, adopted_saved_tokens_total: 400 },
      // Simulate backend setting legacy `roi` to ledger totals while exposing explicit `session_roi` & `ledger_roi`
      roi: ledgerRoi,
      session_roi: sessionRoi,
      ledger_roi: ledgerRoi,
    });
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsFromHealth(health));

    render(
      <ToastProvider>
        <ProxyPage health={health} authRevision={0} />
      </ToastProvider>,
    );

    const kpiStrip = await screen.findByTestId('proxy-kpi-strip');
    // Default scope MUST be strictly Session — never mixing Session count (2) with Ledger USD ($4.50)!
    expect(kpiStrip).toHaveAttribute('data-scope', 'session');
    expect(within(kpiStrip).getByText('$0.0012')).toBeInTheDocument();
    expect(within(kpiStrip).getByText('400')).toBeInTheDocument();
    expect(within(kpiStrip).getByText('10.0%')).toBeInTheDocument();
    expect(within(kpiStrip).getByText('请求 2 · 透传 1')).toBeInTheDocument();
    expect(within(kpiStrip).queryByText('$4.50')).not.toBeInTheDocument();

    // Switch to Ledger scope -> all 3 cards switch atomically to Ledger
    fireEvent.click(screen.getByRole('button', { name: '历史账本 Ledger' }));
    expect(kpiStrip).toHaveAttribute('data-scope', 'ledger');
    expect(within(kpiStrip).getByText('$4.50')).toBeInTheDocument();
    expect(within(kpiStrip).getByText('250,000')).toBeInTheDocument();
    expect(within(kpiStrip).getByText('32.5%')).toBeInTheDocument();
    expect(within(kpiStrip).getByText('请求 500 · 透传 120')).toBeInTheDocument();
  });

  it('R2-P2-09: InsightsPage labels rendered data strictly by dataKey during range switches and after failed switch', async () => {
    const series24h: SavingsSeries = {
      range: '24h',
      step_seconds: 3600,
      start: 1700000000,
      end: 1700007200,
      points: [
        { t: 1700000000, proxy_orig: 20000, proxy_saved: 5000, compile_orig: 0, compile_saved: 0, dry_run_orig: 0, dry_run_saved: 0, events: 5 },
      ],
      totals: {
        orig_tokens: 20000,
        saved_tokens: 5000,
        ratio_pct: 25,
        proxy_saved: 5000,
        compile_saved: 0,
        dry_run_orig: 0,
        dry_run_saved: 0,
        events: 5,
      },
      proxy_actual: {
        requests: 5,
        adopted_requests: 3,
        passthrough_requests: 2,
        total_orig_tokens: 20000,
        total_sent_tokens: 15000,
        adopted_orig_tokens: 12000,
        saved_tokens: 5000,
        full_traffic_savings_rate_pct: 25.0,
        hit_only_compression_rate_pct: 41.7,
        passthrough_ratio_pct: 40.0,
      },
      note: '',
    };
    const series1h: SavingsSeries = {
      ...series24h,
      range: '1h',
      step_seconds: 60,
      proxy_actual: {
        ...series24h.proxy_actual!,
        requests: 1,
        saved_tokens: 320,
      },
    };

    let rejectPending1h!: (err: Error) => void;
    const pending1h = new Promise<SavingsSeries>((_res, rej) => {
      rejectPending1h = rej;
    });

    const getSavingsSpy = vi
      .spyOn(apiClient, 'getSavings')
      .mockResolvedValueOnce(series24h)
      .mockReturnValueOnce(pending1h)
      .mockResolvedValueOnce(series1h);

    render(<InsightsPage health={makeBaseHealth()} authRevision={0} />);

    // Initial 24h data loaded
    const grid = await screen.findByTestId('honest-metrics-grid');
    expect(within(grid).getByText('净成本节省 (近 24 小时)')).toBeInTheDocument();
    expect(within(grid).getByText('5,000')).toBeInTheDocument();

    // Click 1h tab -> while in-flight, old 24h data stays labeled as 近 24 小时 (NOT 近 1 小时!)
    fireEvent.click(screen.getByRole('tab', { name: '1h' }));
    expect(await screen.findByTestId('insights-range-switching')).toHaveTextContent(
      '正在切换至 近 1 小时…（当前仍显示 近 24 小时）',
    );
    expect(within(grid).getByText('净成本节省 (近 24 小时)')).toBeInTheDocument();
    expect(within(grid).queryByText('净成本节省 (近 1 小时)')).not.toBeInTheDocument();

    // 1h fetch fails -> stays labeled as 近 24 小时 with explicit fallback warning!
    await act(async () => {
      rejectPending1h(new Error('查询超时'));
      await Promise.resolve();
    });
    expect(await screen.findByTestId('insights-range-fallback')).toHaveTextContent('切换失败，仍显示 近 24 小时');
    expect(within(grid).getByText('净成本节省 (近 24 小时)')).toBeInTheDocument();
    expect(within(grid).queryByText('净成本节省 (近 1 小时)')).not.toBeInTheDocument();

    // Retry succeeds -> updates cleanly to 近 1 小时 & 320
    fireEvent.click(screen.getByRole('button', { name: '重试' }));
    await waitFor(() => {
      expect(getSavingsSpy).toHaveBeenCalledTimes(3);
      expect(within(grid).getByText('净成本节省 (近 1 小时)')).toBeInTheDocument();
      expect(within(grid).getByText('320')).toBeInTheDocument();
    });
  });

  it('R2-P1-01/02/04 & R2-P2-01/03: Insights renders coverage metadata, legacy v1 warning, MeteringQuality, and full operating cost breakdown', async () => {
    const series: SavingsSeries = {
      range: '7d',
      step_seconds: 21600,
      start: 1700000000,
      end: 1700604800,
      points: [
        { t: 1700000000, proxy_orig: 100000, proxy_saved: 30000, compile_orig: 0, compile_saved: 0, dry_run_orig: 0, dry_run_saved: 0, events: 95 },
      ],
      totals: {
        orig_tokens: 100000,
        saved_tokens: 30000,
        ratio_pct: 30,
        proxy_saved: 30000,
        compile_saved: 0,
        dry_run_orig: 0,
        dry_run_saved: 0,
        events: 95,
      },
      note: '',
      coverage: {
        requested_start: 1700000000,
        effective_start: 1700100000,
        effective_end: 1700604800,
        complete: false,
        dropped_entries: 120,
        total_proxy_requests: 100,
        metered_requests: 95,
        unmetered_requests: 5,
        metering_coverage_pct: 95.0,
        contains_legacy_v1_data: true,
      },
      net_savings: {
        original_estimated_cost_usd: 10.0,
        proxy_gross_saved_usd: 3.0,
        compiler_cost_usd: 0.75,
        validator_cost_usd: 0.2,
        total_operating_cost_usd: 0.95,
        cost_breakdown: {
          sync_compile_usd: 0.4,
          async_warmup_usd: 0.25,
          fallback_compile_usd: 0.1,
          validator_usd: 0.15,
          reader_usd: 0.05,
          manual_workbench_usd: 0.08,
          dry_run_usd: 0.03,
        },
        net_saved_usd: 2.05,
        net_cost_reduction_pct: 20.5,
        compiler_cost_ratio_pct: 31.7,
        upstream_cache_saved_usd: 0.5,
        metering_precision: 'mixed',
        metering_quality: {
          original: 'tokenizer',
          sent: 'provider',
          savings: 'estimated',
          pricing: 'profile_estimate',
        },
        pricing_snapshot_applied: false,
        pricing_configured: true,
        currency: 'USD',
      },
    };

    vi.spyOn(apiClient, 'getSavings').mockResolvedValueOnce(series);

    render(<InsightsPage health={makeBaseHealth()} authRevision={0} />);

    const coverageBar = await screen.findByTestId('insights-coverage-bar');
    expect(coverageBar).toHaveTextContent('已计量请求 95 / 100 · 覆盖率 95.0%');
    expect(coverageBar).toHaveTextContent('未计量旁路/超限 5 条');
    expect(coverageBar).toHaveTextContent('部分明细已裁剪 (120 条)');
    expect(coverageBar).toHaveTextContent(/包含旧版 \(v1\) 统计数据/);

    const waterfall = screen.getByTestId('cost-waterfall-ledger');
    expect(waterfall).toHaveTextContent('后台异步预热成本');
    expect(waterfall).toHaveTextContent('+$0.2500');
    expect(waterfall).toHaveTextContent('备用模型编译成本');
    expect(waterfall).toHaveTextContent('+$0.1000');
    expect(waterfall).toHaveTextContent('独立盲读阅读器成本');
    expect(waterfall).toHaveTextContent('+$0.0500');
    expect(waterfall).toHaveTextContent('手动编译台开销（独立）');
    expect(waterfall).toHaveTextContent('$0.0800');
    expect(waterfall).toHaveTextContent('Dry-Run 实验开销（独立）');
    expect(waterfall).toHaveTextContent('$0.0300');
    expect(within(waterfall).getByTestId('ledger-metering-quality')).toHaveTextContent('方案默认费率估算');
  });

  it('R2-P2-10 & R2-P2-08: renders PersistenceHealth warning banner on non-ok status and effective policy transparency in modularized SettingsPage', async () => {
    const degradedHealth = makeBaseHealth({
      persistence_health: {
        status: 'degraded',
        last_success_at: '14:32:08',
        failed_writes: 3,
        last_error: 'disk full',
        pending_events: 12,
      },
      configured_preset: 'balanced',
      policy_revision: 7,
      override_sources: {
        dry_run: 'runtime_api',
        tool_result_distill: 'cli_flag',
      },
    });

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        return new Response(JSON.stringify(degradedHealth), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.includes('/api/config')) {
        return new Response(
          JSON.stringify({
            active_profile: 'main',
            config_path: '~/.babel_config.json',
            cache_path: '~/.babel_cache.json',
            cache_count: 8,
            cache_bytes: 2048,
            configured_preset: 'balanced',
            policy_revision: 7,
            effective_policy: degradedHealth.proxy_speed,
            override_sources: {
              dry_run: 'runtime_api',
              tool_result_distill: 'cli_flag',
            },
            profiles: {
              main: {
                name: 'main',
                api_key_masked: 'sk-***',
                has_api_key: true,
                base_url: 'https://api.deepseek.com/chat/completions',
                model: 'deepseek-chat',
                upstream_url: '',
                upstream_openai: 'https://api.openai.com/v1',
                upstream_anthropic: 'https://api.anthropic.com',
                upstream_gemini: '',
                token_encoding: 'o200k_base',
                validation_mode: 'compare',
                reader_profile: '',
                audit_profile: '',
                fallback_profile: '',
                disable_thinking: true,
                reasoning_effort: '',
                compiler_input_usd_per_1m: 0.14,
                compiler_output_usd_per_1m: 0.28,
                consumer_input_usd_per_1m: 3,
                cache_read_discount: 0.9,
                strategy_preset: 'balanced',
              },
            },
            token_encodings: ['o200k_base', 'estimate'],
            validation_modes: ['compare', 'blind'],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
    });

    render(<App initialTab="settings" />);

    // R2-P2-10: PersistenceHealth banner appears with last success time + failed writes + error
    const phBanner = await screen.findByTestId('persistence-health-banner');
    expect(phBanner).toHaveTextContent('账本持久化降级');
    expect(phBanner).toHaveTextContent('上次成功保存：14:32:08');
    expect(phBanner).toHaveTextContent('失败 3 次');
    expect(phBanner).toHaveTextContent('待落盘 12 条');
    expect(phBanner).toHaveTextContent('disk full');

    // R2-P2-08: Effective policy snapshot in StrategySettings shows preset, rev, and override sources
    const policySummary = await screen.findByTestId('effective-policy-summary');
    expect(policySummary).toHaveTextContent('配置预设：平衡模式');
    expect(policySummary).toHaveTextContent('策略版本 rev #7');
    expect(policySummary).toHaveTextContent('存在 2 项覆盖');
    expect(policySummary).toHaveTextContent('dry_run ← runtime_api');
    expect(policySummary).toHaveTextContent('tool_result_distill ← cli_flag');
  });
});
