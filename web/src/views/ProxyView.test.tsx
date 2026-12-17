import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { BabelApiError, apiClient } from '../api/client';
import type { HealthResponse, ProxyLog, ProxyLogsResponse } from '../api/types';
import { ToastProvider } from '../components/ui/ToastProvider';
import ProxyLogStream from '../components/proxy/ProxyLogStream';
import ProxyView from './ProxyView';

function makeHealth(requestsTotal = 40): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.0.0',
    compiler_status: 'ready',
    policy_mode: 'active',
    strategy_preset: 'balanced',
    circuit: { state: 'OPEN', failures: 3, threshold: 3, remaining_sec: 25 },
    concurrency: { limit: 4, in_flight: 0, fg_waiting: 0 },
    adaptive_concurrency: { limit: 4, rate_limit_total: 0, waiters: 0 },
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
      requests_total: requestsTotal,
      adopted_total: requestsTotal > 0 ? 24 : 0,
      adopted_orig_tokens_total: requestsTotal > 0 ? 20000 : 0,
      adopted_saved_tokens_total: requestsTotal > 0 ? 8400 : 0,
      fast_path_hit_total: requestsTotal > 0 ? 6 : 0,
      passthrough_total: requestsTotal > 0 ? 10 : 0,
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
      compile_samples_total: requestsTotal > 0 ? 12 : 0,
      compile_under_2s_total: 11,
      compile_over_2s_total: 1,
      compile_ms_window_count: 12,
      compile_ms_p50: 320,
      compile_ms_p95: 890,
      compile_ms_max: 1100,
      local_fast_total: 6,
      cache_hit_total: 18,
      cache_miss_total: 6,
      cache_prefix_protected_total: 0,
      chunk_cache_hit_total: 0,
      upstream_prompt_tokens_total: requestsTotal > 0 ? 11600 : 0,
      upstream_cached_tokens_total: 3000,
      upstream_cache_creation_tokens_total: 0,
      compiler_calls_total: 10,
      compiler_prompt_tokens_total: 2000,
      compiler_completion_tokens_total: 800,
      tool_result_compacted_total: 0,
      compiler_failover_total: 0,
      compiler_rate_limit_total: 0,
      warmup_shed_total: 0,
      chunk_singleflight_saved_total: 0,
      literal_repair_attempt_total: 0,
      literal_repair_success_total: 0,
      tool_result_distilled_total: 2,
    },
    roi: {
      adopted_saved_tokens: requestsTotal > 0 ? 8400 : 0,
      compiler_calls: 10,
      compiler_input_tokens: 2000,
      compiler_output_tokens: 800,
      compiler_total_tokens: 2800,
      net_saved_tokens: requestsTotal > 0 ? 5600 : 0,
      upstream_prompt_tokens: 11600,
      upstream_cached_tokens: 3000,
      upstream_cache_creation_tokens: 0,
      break_even_reached: true,
      pricing_configured: false,
      compiler_cost_usd: 0,
      compiler_cost_usd_exact: 0,
      consumer_gross_saved_usd: 0,
      upstream_cache_saved_usd: 0,
      net_saved_usd: 0,
      net_saved_usd_exact: 0,
      combined_saved_usd: 0,
      roi_multiple: null,
      cost_break_even_reached: false,
      token_encoding: 'o200k_base',
      measurement_kind: 'exact',
      pricing_disclaimer: '',
      proxy_full_orig_tokens: requestsTotal > 0 ? 30000 : 0,
      proxy_full_sent_tokens: requestsTotal > 0 ? 21600 : 0,
      full_traffic_savings_rate_pct: requestsTotal > 0 ? 28.0 : 0,
      hit_only_compression_rate_pct: requestsTotal > 0 ? 42.0 : 0,
    },
    breakdown: {
      by_role: {},
      by_protocol: requestsTotal > 0 ? { anthropic: { requests: 18, saved_tokens: 4200 }, openai: { requests: 14, saved_tokens: 3100 } } : {},
    },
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
      consumer_input_usd_per_1m: 0,
      cache_read_discount: 0,
    },
    cache: { entries: 4, bytes: 1024 },
    listen: { addr: '127.0.0.1:8080', mode: 'loopback', port: 8080, is_custom_port: false },
  };
}

function makeLogsResponse(logs: ProxyLog[], page = 1, totalPages = 1, requestsTotal = 40): ProxyLogsResponse {
  const h = makeHealth(requestsTotal);
  return {
    redact_enabled: true,
    circuit: h.circuit,
    concurrency: h.concurrency,
    adaptive_concurrency: h.adaptive_concurrency,
    proxy_speed: h.proxy_speed,
    metrics: h.metrics,
    roi: h.roi,
    breakdown: h.breakdown,
    storage: {
      entries: logs.length,
      max_entries: 500,
      unique_bytes: 1024,
      logical_bytes: 2048,
      dedup_saved_bytes: 1024,
      max_bytes: 1048576,
      evicted_bodies: 0,
    },
    setup: {
      upstream_openai: h.profile.upstream_openai,
      upstream_anthropic: h.profile.upstream_anthropic,
      upstream_gemini: h.profile.upstream_gemini,
      upstream_url: '',
      compiler_url: 'https://api.deepseek.com',
      fallback_profile: '',
    },
    logs,
    pagination: {
      page,
      page_size: 20,
      total_logs: logs.length,
      filtered_total: logs.length,
      total_pages: totalPages,
    },
  };
}

describe('ProxyView', () => {
  const originalLocation = window.location;

  beforeEach(() => {
    vi.restoreAllMocks();
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: {
        protocol: 'https:',
        host: 'babel.proxy.internal:8443',
        origin: 'https://babel.proxy.internal:8443',
      },
    });
  });

  afterEach(() => {
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: originalLocation,
    });
  });

  it('renders State A focused 3-step first-run onboarding on 0 traffic with reverse-proxy & custom-port commands (P1-04)', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    });

    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([], 1, 1, 0));

    render(
      <ToastProvider>
        <ProxyView health={makeHealth(0)} authRevision={0} />
      </ToastProvider>,
    );

    const onboarding = await screen.findByTestId('first-run-onboarding');
    expect(within(onboarding).getByText('连接你的 AI 客户端')).toBeInTheDocument();
    expect(within(onboarding).getByText(/等待第一条客户端请求/)).toBeInTheDocument();
    // Reverse proxy recommends env var directly
    expect(within(onboarding).getByTestId('first-run-command')).toHaveTextContent(
      'export ANTHROPIC_BASE_URL="https://babel.proxy.internal:8443"',
    );
    // Zero-value KPI cards must NOT clutter State A
    expect(screen.queryByTestId('proxy-kpi-strip')).not.toBeInTheDocument();

    // Expand full 7-tab matrix and check keyboard Arrow navigation
    fireEvent.click(within(onboarding).getByRole('button', { name: /查看 LAN \/ 全部接入方式/ }));
    const tablist = screen.getByRole('tablist', { name: '客户端接入方式' });
    const tabs = within(tablist).getAllByRole('tab');
    expect(tabs).toHaveLength(7);

    tabs[0].focus();
    fireEvent.keyDown(tabs[0], { key: 'ArrowRight' });
    expect(tabs[1]).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByText(/export OPENAI_BASE_URL="https:\/\/babel\.proxy\.internal:8443\/v1"/)).toBeInTheDocument();
  });

  it('renders State B compact live console with decoupled 3 test actions, Dry-Run/distill/circuit controls, and signed USD (P1-03)', async () => {
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([]));
    const postSpy = vi.spyOn(apiClient, 'postLogAction').mockImplementation(async (req) => ({
      status: 'ok',
      redact_enabled: true,
      circuit: { state: req.action === 'reset_circuit' ? 'CLOSED' : 'OPEN' },
      proxy_speed: {
        ...makeHealth().proxy_speed,
        dry_run: req.dry_run ?? false,
        tool_result_distill: (req.tool_result_distill as string) || 'epoch',
      },
    }));
    const upSpy = vi.spyOn(apiClient, 'testUpstream').mockResolvedValue({
      ok: true,
      test_kind: 'upstream',
      protocol: 'anthropic',
      configured: true,
      reachable: true,
      auth_checked: true,
      status_code: 200,
      latency_ms: 48,
      target_url: 'https://api.anthropic.com',
      detail: '上游可达',
    });
    const compSpy = vi.spyOn(apiClient, 'testCompiler').mockResolvedValue({
      ok: true,
      test_kind: 'compiler',
      detail: '200 OK',
      latency_ms: 95,
      status_code: 200,
      target_url: 'https://api.deepseek.com/chat/completions',
      model: 'deepseek-chat',
    });
    const proxySpy = vi.spyOn(apiClient, 'testProxy').mockResolvedValue({
      ok: true,
      test_kind: 'proxy',
      protocol: 'anthropic',
      upstream_configured: true,
      upstream_forwarded: true,
      upstream_status: 200,
      target_url: 'https://api.anthropic.com',
      decision: 'adopted',
      reason_code: 'adopted_local',
      reason_label: '本地无损压缩',
      original_tokens: 120,
      compiled_tokens: 80,
      saved_tokens: 40,
      savings_pct: 33.3,
      latency_ms: 62,
      detail: '完整代理链路通过',
    });

    const healthNegUsd = makeHealth(40);
    healthNegUsd.roi = { ...healthNegUsd.roi, pricing_configured: true, net_saved_usd: -0.0001 };

    const onRefreshHealth = vi.fn();
    render(
      <ToastProvider>
        <ProxyView health={healthNegUsd} authRevision={0} onRefreshHealth={onRefreshHealth} />
      </ToastProvider>,
    );

    // Negative USD renders as -$0.0001 (never $-0.0001)
    expect(screen.getByText('-$0.0001')).toBeInTheDocument();

    // Open decoupled 3-way test panel (P1-03)
    fireEvent.click(screen.getByRole('button', { name: '链路测试' }));
    const keyInput = screen.getByLabelText('一次性上游测试 API Key（仅内存）') as HTMLInputElement;
    expect(keyInput.type).toBe('password');
    fireEvent.change(keyInput, { target: { value: 'sk-transient-key' } });

    fireEvent.click(screen.getByRole('button', { name: '测试上游连接' }));
    await waitFor(() => {
      expect(upSpy).toHaveBeenCalledWith(expect.objectContaining({ protocol: 'anthropic', api_key: 'sk-transient-key' }));
    });

    fireEvent.click(screen.getByRole('button', { name: '测试编译器' }));
    await waitFor(() => {
      expect(compSpy).toHaveBeenCalledTimes(1);
    });

    fireEvent.click(screen.getByRole('button', { name: '测试完整代理链路' }));
    await waitFor(() => {
      expect(proxySpy).toHaveBeenCalledWith(
        expect.objectContaining({ protocol: 'anthropic', upstream_api_key: 'sk-transient-key' }),
      );
    });
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);

    // Open strategy drawer and toggle Dry-Run / Distill / Reset Circuit
    fireEvent.click(screen.getByRole('button', { name: '调整策略' }));
    fireEvent.click(screen.getByRole('button', { name: 'Dry-Run 已关闭' }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith({ action: 'update_policy', dry_run: true });
    });

    fireEvent.click(screen.getByRole('button', { name: '激进蒸馏' }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith({ action: 'update_policy', tool_result_distill: 'aggressive' });
    });

    fireEvent.click(screen.getAllByRole('button', { name: /立即恢复编译/ })[0]);
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith({ action: 'reset_circuit' });
    });
  });

  it('sends independent server-side protocol query param (P2-01), opens Request Inspector drawer, and deduplicates paginated JSON export', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    const createObjectURL = vi.fn((_blob: Blob) => 'blob:mock-url');
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: createObjectURL });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() });

    const summaryLog: ProxyLog = {
      id: 'log-1',
      timestamp: '2026-12-12 00:01:00',
      protocol: 'anthropic',
      client_name: 'Claude Code',
      dialect: 'mixed',
      decision: 'adopted',
      reason_code: 'adopted_cache',
      reason_label: '命中编译缓存',
      role: 'system',
      original: '',
      compiled: '',
      ratio: '-39.1%',
      cache_hit: true,
      redacted: true,
      text_omitted: true,
      original_chars: 280,
      compiled_chars: 110,
      stages: [
        { name: 'extract', label: '提取文本块', status: 'ok', duration_ms: 0.2 },
        { name: 'cache', label: '命中编译缓存', status: 'ok', duration_ms: 0.1 },
      ],
      metering: {
        original_tokens: 8420,
        sent_tokens: 5128,
        saved_tokens: 3292,
        compiler_input_tokens: 0,
        compiler_output_tokens: 0,
        validator_input_tokens: 0,
        validator_output_tokens: 0,
        precision: 'exact',
        gross_saved_usd: 0.0099,
        compiler_cost_usd: 0,
        validator_cost_usd: 0,
        net_saved_usd: 0.0099,
      },
    };

    const getLogsMock = vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([summaryLog], 1, 1));
    const detailSpy = vi.spyOn(apiClient, 'getLogDetail').mockResolvedValueOnce({
      log: {
        ...summaryLog,
        text_omitted: false,
        original: 'System prompt with secret sk-proj-abcdefghijklmnop123456',
        compiled: '∀sys\n├secret: sk-proj-abcdefghijklmnop123456',
      },
    });

    render(
      <ToastProvider>
        <ProxyView health={makeHealth(40)} authRevision={0} />
      </ToastProvider>,
    );

    // Filter by protocol=anthropic -> sent as independent query param (NOT stuffed into `q`)
    fireEvent.change(await screen.findByLabelText('协议筛选'), { target: { value: 'anthropic' } });
    await waitFor(() => {
      expect(getLogsMock).toHaveBeenLastCalledWith(
        expect.objectContaining({ protocol: 'anthropic', q: undefined }),
        expect.any(AbortSignal),
      );
    });

    // Click row -> opens Request Inspector drawer with 3 tabs + Why Adopted + DiffViewer
    const rowBtn = await screen.findByRole('button', { name: /2026-12-12 00:01:00/ });
    fireEvent.click(rowBtn);

    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledWith('log-1', expect.any(AbortSignal));
    });
    const drawer = await screen.findByTestId('request-inspector-drawer');
    expect(within(drawer).getByText(/8,420 → 5,128 Token/)).toBeInTheDocument();
    expect(within(drawer).getByText('本次为什么采用？')).toBeInTheDocument();
    expect(within(drawer).getByRole('tab', { name: '原文对比' })).toBeInTheDocument();
    expect(within(drawer).getByRole('tab', { name: '处理过程' })).toBeInTheDocument();
    expect(within(drawer).getByRole('tab', { name: '计量详情' })).toBeInTheDocument();

    // Switch to Metering tab -> shows exact precision & cost
    fireEvent.click(within(drawer).getByRole('tab', { name: '计量详情' }));
    expect(within(drawer).getByText('请求时刻价格快照与净成本')).toBeInTheDocument();
    expect(within(drawer).getAllByText('$0.0099').length).toBeGreaterThanOrEqual(1);

    // Copy redacted diagnostics
    fireEvent.click(within(drawer).getByRole('button', { name: /复制脱敏诊断/ }));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledTimes(1);
    });
    const copiedDiag = writeText.mock.calls[0][0] as string;
    expect(copiedDiag).toContain('sk-***[REDACTED]');
    expect(copiedDiag).not.toContain('abcdefghijklmnop123456');

    fireEvent.click(within(drawer).getByRole('button', { name: '关闭详情抽屉' }));

    // Paginated JSON export deduplicates overlapping records
    getLogsMock
      .mockResolvedValueOnce(
        makeLogsResponse(
          [
            { ...summaryLog, id: 'log-1', original: 'orig1', compiled: 'comp1', text_omitted: false },
            { ...summaryLog, id: 'log-2', original: 'orig2', compiled: 'comp2', text_omitted: false },
          ],
          1,
          2,
        ),
      )
      .mockResolvedValueOnce(
        makeLogsResponse(
          [
            { ...summaryLog, id: 'log-2', original: 'orig2', compiled: 'comp2', text_omitted: false },
            { ...summaryLog, id: 'log-3', original: 'orig3', compiled: 'comp3', text_omitted: false },
          ],
          2,
          2,
        ),
      );

    fireEvent.click(screen.getByRole('button', { name: /导出 JSON/ }));
    await waitFor(() => {
      expect(clickSpy).toHaveBeenCalledTimes(1);
    });
    const exportedBlob = createObjectURL.mock.calls[0][0] as Blob;
    const blobText = await new Promise<string>((resolve) => {
      const reader = new FileReader();
      reader.onload = () => resolve(String(reader.result || ''));
      reader.readAsText(exportedBlob);
    });
    const exported = JSON.parse(blobText);
    expect(exported.count).toBe(3);
    expect(exported.logs.map((l: ProxyLog) => l.id)).toEqual(['log-1', 'log-2', 'log-3']);
  });

  it('surfaces 401 auth error cleanly with retry action and closes ConfirmDialog when clearLogs fails', async () => {
    vi.spyOn(apiClient, 'getLogs').mockRejectedValueOnce(
      new BabelApiError('管理口令无效', { status: 401, authRequired: true }),
    );
    vi.spyOn(apiClient, 'clearLogs').mockRejectedValueOnce(new BabelApiError('HTTP 415', { status: 415 }));

    render(
      <ToastProvider>
        <ProxyView health={makeHealth(40)} authRevision={0} />
      </ToastProvider>,
    );

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(/管理接口需要鉴权：管理口令无效/);
    expect(within(alert).getByRole('button', { name: '重试' })).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '清空' }));
    const confirmDialog = await screen.findByRole('dialog', { name: '清空实时代理日志' });
    fireEvent.click(within(confirmDialog).getByRole('button', { name: '确认清空' }));

    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '清空实时代理日志' })).not.toBeInTheDocument();
    });
    expect(await screen.findByText('清空日志失败')).toBeInTheDocument();
  });

  it('keeps 3D lattice collapsed/static by default and expands on demand with opt-in interactive 3D toggle', async () => {
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([]));

    render(
      <ToastProvider>
        <ProxyView health={makeHealth(40)} authRevision={0} />
      </ToastProvider>,
    );

    const lattice = await screen.findByTestId('proxy-lattice-showcase');
    // Collapsed by default so live requests stay above the fold
    expect(within(lattice).getByRole('button', { name: /展开压缩拓扑/ })).toBeInTheDocument();
    expect(lattice.querySelector('svg[data-lattice-mode="static-fallback"]')).toBeNull();

    // Expanding shows low-power static compression topology first (no eager WebGL!)
    fireEvent.click(within(lattice).getByRole('button', { name: /展开压缩拓扑/ }));
    expect(lattice.querySelector('[data-lattice-mode="static-fallback"]')).not.toBeNull();
    expect(within(lattice).getByRole('button', { name: '启用交互式 3D' })).toBeInTheDocument();
    fireEvent.click(within(lattice).getByRole('button', { name: '放大画布' }));
    expect(within(lattice).getByRole('button', { name: '紧凑高度' })).toBeInTheDocument();
  });

  it('discloses Dry-Run model billing, frozen started_preset/instant label, mixed_policy and completed_at cutoff', async () => {
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([]));
    vi.spyOn(apiClient, 'postLogAction').mockResolvedValue({
      status: 'ok',
      redact_enabled: false,
      circuit: { state: 'CLOSED' },
      proxy_mode: 'dry_run',
      policy_mode: 'dry_run',
      proxy_speed: {
        ...makeHealth(40).proxy_speed,
        dry_run: true,
        proxy_mode: 'dry_run',
      },
    });
    vi.spyOn(apiClient, 'getDryRunLab').mockResolvedValue({
      active: false,
      proxy_mode: 'passthrough',
      experiment_state: 'completed',
      active_preset: 'instant',
      started_preset: 'instant',
      current_preset: 'local_only',
      mixed_policy: true,
      session_id: 'dr-frozen-1',
      completed_at: '2026-12-14T08:00:00Z',
      elapsed_sec: 12,
      observed_requests: 3,
      would_adopt_requests: 2,
      total_orig_tokens: 1500,
      potential_saved_tokens: 300,
      potential_savings_rate_pct: 20,
      estimated_compiler_cost_usd: 0.002,
      estimated_net_saved_usd: 0.004,
      strategy_comparison: [
        {
          strategy: 'local_only',
          label: '本地压缩',
          potential_saved_tokens: 120,
          potential_savings_rate_pct: 8,
          estimated_overhead: 'low',
          estimated_compiler_cost_usd: 0,
          comparability: 'partial_measured',
        },
        {
          strategy: 'balanced',
          label: '混合策略实验（起始：极速模式）',
          potential_saved_tokens: 300,
          potential_savings_rate_pct: 20,
          estimated_overhead: 'medium',
          estimated_compiler_cost_usd: 0.002,
          comparability: 'measured',
          effective_preset: 'instant',
        },
      ],
      recent_samples: [],
    });

    render(
      <ToastProvider>
        <ProxyView health={makeHealth(40)} authRevision={0} />
      </ToastProvider>,
    );

    fireEvent.click(await screen.findByRole('button', { name: 'Dry-Run 实验室' }));
    const labPanel = await screen.findByTestId('dry-run-lab-panel');
    expect(labPanel).toHaveTextContent('实验策略：极速模式');
    expect(labPanel).toHaveTextContent('混合策略实验');
    expect(labPanel).toHaveTextContent('快照截止 2026-12-14T08:00:00Z');
    expect(labPanel).toHaveTextContent('产生实际费用');
  });

  it('deduplicates Dry-Run labels in LiveRequestList and localizes snake_case stage methods in RequestInspectorDrawer (UI-6, UI-7)', async () => {
    const dryRunLog: ProxyLog = {
      id: 'dr-live-1',
      timestamp: '2026-12-17 08:05:00',
      protocol: 'anthropic',
      client_name: 'Claude Code',
      dialect: 'mixed',
      mode: 'dry_run',
      decision: 'dry_run_would_adopt',
      reason_code: 'dry_run',
      role: 'system',
      original: 'orig prompt',
      compiled: 'comp prompt',
      ratio: '-30.0%',
      cache_hit: false,
      redacted: false,
    };
    const dedupLog: ProxyLog = {
      id: 'dedup-live-1',
      timestamp: '2026-12-17 08:05:01',
      protocol: 'anthropic',
      client_name: 'Claude Code',
      dialect: 'mixed',
      decision: 'local_fast',
      strategy: 'code_block_dedup',
      reason_code: 'adopted_local',
      validation_method: 'duplicate_backref',
      role: 'tool',
      original: 'fn main() { println!("hi"); }',
      compiled: '[babel-ref: duplicate code block]',
      ratio: '-80.0%',
      cache_hit: false,
      redacted: false,
      stages: [
        { name: 'dedup', label: '重复代码块折叠', status: 'passed', executed: true, method: 'code_block_dedup', duration_ms: 0.3 },
        { name: 'compound', label: '本地压缩', status: 'passed', executed: true, method: 'code_block_dedup+tool_result_distill', duration_ms: 0.43 },
        { name: 'tool_dedup', label: '工具结果去重', status: 'passed', executed: true, method: 'tool_result_dedup', duration_ms: 0.2 },
        { name: 'distill', label: '历史工具摘要', status: 'skipped', executed: false, method: 'tool_result_distill', duration_ms: 0 },
        { name: 'cache', label: '编译缓存查询', status: 'skipped', executed: false, method: 'compile_cache', duration_ms: 0 },
        { name: 'local', label: '本地快路径', status: 'passed', executed: true, method: 'local_fast', duration_ms: 0.1 },
      ],
    };

    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([dryRunLog, dedupLog], 1, 1));

    render(
      <ToastProvider>
        <ProxyView health={makeHealth(40)} authRevision={0} />
      </ToastProvider>,
    );

    const dryRunRow = await screen.findByRole('button', { name: /2026-12-17 08:05:00/ });
    expect(within(dryRunRow).getAllByText('Dry-Run')).toHaveLength(1);

    const dedupRow = screen.getByRole('button', { name: /2026-12-17 08:05:01/ });
    fireEvent.click(dedupRow);

    const drawer = await screen.findByTestId('request-inspector-drawer');
    expect(within(drawer).getByText('策略 代码块无损去重')).toBeInTheDocument();
    expect(within(drawer).getByText('代码块无损去重')).toBeInTheDocument();
    const compoundChip = within(drawer).getByText('代码块无损去重 + 历史工具摘要蒸馏');
    expect(compoundChip).toHaveAttribute('title', '代码块无损去重 + 历史工具摘要蒸馏');
    expect(compoundChip).toHaveClass('truncate');
    expect(within(drawer).getByText('工具结果无损去重')).toBeInTheDocument();
    expect(within(drawer).getByText('历史工具摘要蒸馏')).toBeInTheDocument();
    expect(within(drawer).getByText('编译缓存复用')).toBeInTheDocument();
    expect(within(drawer).getByText('本地无损快路径')).toBeInTheDocument();
    expect(within(drawer).queryByText('tool_result_distill')).not.toBeInTheDocument();
    expect(within(drawer).queryByText('code_block_dedup')).not.toBeInTheDocument();
    expect(within(drawer).queryByText('code_block_dedup+tool_result_distill')).not.toBeInTheDocument();
  });

  it('redacts nested secrets in stages, block_reasons, reason_detail, and why_adopted during LiveRequestList and ProxyLogStream JSON export (SEC-02)', async () => {
    const secretQuery = 'AIzaSySecret1234567890';
    const secretSK = 'sk-proj-secret1234567890abcdef';
    const secretBearer = 'secret-tok-99999999';
    const secretAssign = 'mySuperSecretKey99';

    const secretLog: ProxyLog = {
      id: 'sec02-export-1',
      timestamp: '2026-12-17 10:15:00',
      protocol: 'gemini',
      dialect: 'mixed',
      decision: 'kept_original',
      role: `tool:?key=${secretQuery}`,
      original: `orig ${secretSK}`,
      compiled: `orig ${secretSK}`,
      ratio: '0.0%',
      cache_hit: false,
      redacted: false,
      reason: `fallback ${secretSK}`,
      reason_code: 'validation_failed_fallback',
      reason_label: `校验失败 Bearer ${secretBearer}`,
      reason_detail: `dropped "https://api.example.com/v1?key=${secretQuery}" api_key="${secretAssign}"`,
      why_adopted: [`why Bearer ${secretBearer}`],
      block_reasons: [
        {
          role: `tool:?key=${secretQuery}`,
          strategy: 'deep',
          reason_code: 'validation_failed_fallback',
          reason_label: `label ${secretSK}`,
        },
      ],
      stages: [
        {
          name: 'validate',
          label: '语义校验',
          executed: true,
          status: 'failed',
          duration_ms: 11,
          detail: `stage ${secretSK}`,
          evidence: [`missing "https://host/v1?key=${secretQuery}"`],
          attempts: [
            {
              attempt: 1,
              method: 'local_guards',
              status: 'failed',
              detail: `attempt Bearer ${secretBearer}`,
              issues: [`dropped "https://host/v1?key=${secretQuery}"`, `token ${secretSK}`],
            },
          ],
        },
      ],
    };

    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    const createObjectURL = vi.fn((_blob: Blob) => 'blob:sec02');
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: createObjectURL });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() });

    const readBlob = (blob: Blob) =>
      new Promise<string>((resolve) => {
        const reader = new FileReader();
        reader.onload = () => resolve(String(reader.result || ''));
        reader.readAsText(blob);
      });

    // 1. LiveRequestList (via ProxyView)
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([secretLog], 1, 1));
    const { unmount } = render(
      <ToastProvider>
        <ProxyView health={makeHealth(40)} authRevision={0} />
      </ToastProvider>,
    );
    await screen.findByText('2026-12-17 10:15:00');
    fireEvent.click(screen.getByRole('button', { name: /导出 JSON/ }));
    await waitFor(() => {
      expect(clickSpy).toHaveBeenCalledTimes(1);
    });
    const liveText = await readBlob(createObjectURL.mock.calls[0][0] as Blob);
    for (const secret of [secretQuery, secretSK, secretBearer, secretAssign]) {
      expect(liveText).not.toContain(secret);
    }
    const liveParsed = JSON.parse(liveText) as { logs: ProxyLog[] };
    expect(liveParsed.logs[0].stages?.[0]?.evidence?.[0]).toBe('missing "https://host/v1?key=***[REDACTED]"');
    expect(liveParsed.logs[0].stages?.[0]?.attempts?.[0]?.issues?.[0]).toBe(
      'dropped "https://host/v1?key=***[REDACTED]"',
    );
    expect(liveParsed.logs[0].reason_detail).toContain('api_key="***[REDACTED]"');
    unmount();

    // 2. ProxyLogStream standalone component
    render(
      <ToastProvider>
        <ProxyLogStream authRevision={0} />
      </ToastProvider>,
    );
    await screen.findByText('2026-12-17 10:15:00');
    fireEvent.click(screen.getByRole('button', { name: /导出 JSON/ }));
    await waitFor(() => {
      expect(clickSpy).toHaveBeenCalledTimes(2);
    });
    const streamText = await readBlob(createObjectURL.mock.calls[1][0] as Blob);
    for (const secret of [secretQuery, secretSK, secretBearer, secretAssign]) {
      expect(streamText).not.toContain(secret);
    }
    const streamParsed = JSON.parse(streamText) as { logs: ProxyLog[] };
    expect(streamParsed.logs[0].stages?.[0]?.attempts?.[0]?.detail).toBe('attempt Bearer ***[REDACTED]');
    expect(streamParsed.logs[0].block_reasons?.[0]?.reason_label).toBe('label sk-***[REDACTED]');
  });
});
