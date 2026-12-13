import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { BabelApiError, apiClient } from '../api/client';
import type { HealthResponse, ProxyLog, ProxyLogsResponse } from '../api/types';
import { ToastProvider } from '../components/ui/ToastProvider';
import ProxyView from './ProxyView';

function makeHealth(): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.8.0',
    circuit: { state: 'OPEN', failures: 3, threshold: 3, remaining_seconds: 25 },
    concurrency: { limit: 4, in_flight: 0 },
    adaptive_concurrency: { current_limit: 4 },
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
      requests_total: 40,
      adopted_total: 24,
      adopted_orig_tokens_total: 20000,
      adopted_saved_tokens_total: 8400,
      fast_path_hit_total: 6,
      passthrough_total: 10,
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
      compile_samples_total: 12,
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
      upstream_prompt_tokens_total: 11600,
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
      adopted_saved_tokens: 8400,
      compiler_calls: 10,
      compiler_input_tokens: 2000,
      compiler_output_tokens: 800,
      compiler_total_tokens: 2800,
      net_saved_tokens: 5600,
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
    },
    breakdown: {
      by_role: {},
      by_protocol: {},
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
    listen: { addr: '127.0.0.1:8080', mode: 'loopback' },
  };
}

function makeLogsResponse(logs: ProxyLog[], page = 1, totalPages = 1): ProxyLogsResponse {
  const h = makeHealth();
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

  it('renders 7 onboarding tabs with reverse-proxy host/port, Arrow keyboard nav, and copy confirmation', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    });

    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([]));

    render(<ProxyView health={makeHealth()} authRevision={0} />);

    const tablist = screen.getByRole('tablist', { name: '客户端接入方式' });
    const tabs = within(tablist).getAllByRole('tab');
    expect(tabs).toHaveLength(7);

    // Claude Code preserves custom reverse-proxy origin + port and notes wrap reuse.
    const tabpanel = screen.getByRole('tabpanel');
    expect(
      within(tabpanel).getByText('export ANTHROPIC_BASE_URL="https://babel.proxy.internal:8443"'),
    ).toBeInTheDocument();
    expect(within(tabpanel).getAllByText(/127\.0\.0\.1:8080/).length).toBeGreaterThanOrEqual(1);

    const copyEnvBtn = screen.getByRole('button', { name: /复制 环境变量直连/ });
    fireEvent.click(copyEnvBtn);
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith('export ANTHROPIC_BASE_URL="https://babel.proxy.internal:8443"');
    });
    expect(await screen.findByText('已复制')).toBeInTheDocument();

    // ArrowRight moves to Codex CLI preserving /v1 on reverse-proxy host:port.
    tabs[0].focus();
    fireEvent.keyDown(tabs[0], { key: 'ArrowRight' });
    expect(tabs[1]).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByText(/export OPENAI_BASE_URL="https:\/\/babel\.proxy\.internal:8443\/v1"/)).toBeInTheDocument();

    // ArrowLeft wraps back to Claude Code, then ArrowLeft wraps to AI prompt generator.
    fireEvent.keyDown(tabs[1], { key: 'ArrowLeft' });
    expect(tabs[0]).toHaveAttribute('aria-selected', 'true');
    fireEvent.keyDown(tabs[0], { key: 'ArrowLeft' });
    expect(tabs[6]).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByText(/可直接发送的配置提示词/)).toBeInTheDocument();
  });

  it('triggers Dry-Run toggle, distill segmented mode, smoke test, and circuit reset', async () => {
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
    const chatSpy = vi.spyOn(apiClient, 'chatCompletions').mockResolvedValue({
      id: 'chatcmpl-1',
      object: 'chat.completion',
      created: 1700000000,
      model: 'deepseek-chat',
      choices: [{ index: 0, message: { role: 'assistant', content: 'OK' }, finish_reason: 'stop' }],
      usage: { prompt_tokens: 42, completion_tokens: 2, total_tokens: 44 },
    });

    const onRefreshHealth = vi.fn();
    render(<ProxyView health={makeHealth()} authRevision={0} onRefreshHealth={onRefreshHealth} />);

    fireEvent.click(screen.getByRole('button', { name: 'Dry-Run 已关闭' }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith({ action: 'update_policy', dry_run: true });
      expect(onRefreshHealth).toHaveBeenCalledTimes(1);
    });

    fireEvent.click(screen.getByRole('button', { name: '激进蒸馏' }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith({ action: 'update_policy', tool_result_distill: 'aggressive' });
      expect(onRefreshHealth).toHaveBeenCalledTimes(2);
    });

    fireEvent.click(screen.getByRole('button', { name: /立即恢复编译/ }));
    await waitFor(() => {
      expect(postSpy).toHaveBeenCalledWith({ action: 'reset_circuit' });
      expect(onRefreshHealth).toHaveBeenCalledTimes(3);
    });

    fireEvent.click(screen.getByRole('button', { name: /发送实测请求/ }));
    await waitFor(() => {
      expect(chatSpy).toHaveBeenCalledTimes(1);
      expect(onRefreshHealth).toHaveBeenCalledTimes(4);
    });
    expect(await screen.findByText(/实测请求完成/)).toBeInTheDocument();
  });

  it('expands lazy log detail with DiffViewer, copies redacted diagnostic, and deduplicates shifted paginated JSON export', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    const createObjectURL = vi.fn((_blob: Blob) => 'blob:mock-url');
    const revokeObjectURL = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: createObjectURL });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: revokeObjectURL });

    const summaryLog: ProxyLog = {
      id: 'log-1',
      timestamp: '2026-12-12 00:01:00',
      protocol: 'openai',
      dialect: 'mixed',
      decision: 'adopted',
      role: 'system',
      original: '',
      compiled: '',
      ratio: '-62.0%',
      cache_hit: true,
      redacted: true,
      text_omitted: true,
      original_chars: 280,
      compiled_chars: 110,
    };

    const getLogsMock = vi.spyOn(apiClient, 'getLogs');
    // 1st call: initial table load
    getLogsMock.mockResolvedValueOnce(makeLogsResponse([summaryLog], 1, 1));
    // 2nd & 3rd calls: paginated export across live-shifting pages (log-2 appears on both page 1 and page 2)
    getLogsMock.mockResolvedValueOnce(
      makeLogsResponse(
        [
          { ...summaryLog, id: 'log-1', original: 'orig1', compiled: 'comp1', text_omitted: false },
          { ...summaryLog, id: 'log-2', original: 'orig2', compiled: 'comp2', text_omitted: false },
        ],
        1,
        2,
      ),
    );
    getLogsMock.mockResolvedValueOnce(
      makeLogsResponse(
        [
          { ...summaryLog, id: 'log-2', original: 'orig2', compiled: 'comp2', text_omitted: false },
          { ...summaryLog, id: 'log-3', original: 'orig3', compiled: 'comp3', text_omitted: false },
        ],
        2,
        2,
      ),
    );

    const detailSpy = vi.spyOn(apiClient, 'getLogDetail').mockResolvedValueOnce({
      log: {
        ...summaryLog,
        text_omitted: false,
        original: 'System prompt with secret sk-proj-abcdefghijklmnop123456',
        compiled: '∀sys\n├secret: sk-proj-abcdefghijklmnop123456',
      },
    });

    render(<ProxyView health={makeHealth()} authRevision={0} />);

    const rowBtn = await screen.findByRole('button', { name: /2026-12-12 00:01:00/ });
    fireEvent.click(rowBtn);

    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledWith('log-1', expect.any(AbortSignal));
    });
    expect(await screen.findByText(/对比视图/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /复制脱敏诊断/ }));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledTimes(1);
    });
    const copiedDiag = writeText.mock.calls[0][0] as string;
    expect(copiedDiag).toContain('sk-***[REDACTED]');
    expect(copiedDiag).not.toContain('abcdefghijklmnop123456');

    // Trigger deduplicated paginated JSON export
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

  it('surfaces 401 auth error cleanly with retry action', async () => {
    vi.spyOn(apiClient, 'getLogs').mockRejectedValueOnce(
      new BabelApiError('管理口令无效', { status: 401, authRequired: true }),
    );

    render(<ProxyView health={makeHealth()} authRevision={0} />);

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(/管理接口需要鉴权：管理口令无效/);
    expect(within(alert).getByRole('button', { name: '重试' })).toBeInTheDocument();
  });

  it('supports transient in-memory smoke Bearer key, graceful 401 guidance, and signed USD formatting', async () => {
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([]));
    const chatSpy = vi
      .spyOn(apiClient, 'chatCompletions')
      .mockRejectedValueOnce(new BabelApiError('Unauthorized', { status: 401, authRequired: false }))
      .mockResolvedValueOnce({
        id: 'chatcmpl-2',
        object: 'chat.completion',
        created: 1700000001,
        model: 'gpt-4o-mini',
        choices: [{ index: 0, message: { role: 'assistant', content: 'OK' }, finish_reason: 'stop' }],
      });

    const healthWithNegativeUsd = makeHealth();
    healthWithNegativeUsd.roi = {
      ...healthWithNegativeUsd.roi,
      pricing_configured: true,
      net_saved_usd: -0.0001,
    };

    render(<ProxyView health={healthWithNegativeUsd} authRevision={0} />);

    // Negative USD formats as -$0.0001 rather than $-0.0001
    expect(screen.getByText(/净省 -\$0\.0001/)).toBeInTheDocument();

    // Unauthenticated smoke 401 shows actionable guidance
    fireEvent.click(screen.getByRole('button', { name: /发送实测请求/ }));
    expect(await screen.findByText(/上游需要 API Key：可在右侧填入一次性测试 Key/)).toBeInTheDocument();

    // Transient Bearer key is passed only in header, toggleable, and never persisted to storage
    const keyInput = screen.getByLabelText('实测请求一次性 API Key（仅内存）') as HTMLInputElement;
    expect(keyInput.type).toBe('password');
    fireEvent.click(screen.getByRole('button', { name: '显示测试 Key' }));
    expect(keyInput.type).toBe('text');
    fireEvent.change(keyInput, { target: { value: 'sk-transient-smoke-123' } });

    fireEvent.click(screen.getByRole('button', { name: /发送实测请求/ }));
    await waitFor(() => {
      expect(chatSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({ model: 'deepseek-chat' }),
        { Authorization: 'Bearer sk-transient-smoke-123' },
      );
    });
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);
  });

  it('renders live 3-step proxy pipeline, interactive 3D lattice showcase, ConfirmDialog clear, word-level diff, and toasts', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    });

    const health = makeHealth();
    health.circuit = { state: 'CLOSED', failures: 0, threshold: 3 };
    health.breakdown = {
      by_protocol: {
        anthropic: { requests: 18, saved_tokens: 4200 },
        openai: { requests: 14, saved_tokens: 3100 },
        gemini: { requests: 8, saved_tokens: 1100 },
      },
      by_role: {},
    };

    const wordDiffLog: ProxyLog = {
      id: 'log-word-1',
      timestamp: '2026-12-12 00:05:00',
      protocol: 'anthropic',
      dialect: 'mixed',
      decision: 'adopted',
      role: 'system',
      original: 'Always validate input parameters strictly before saving',
      compiled: 'Always validate input params before saving',
      ratio: '-30.0%',
      cache_hit: true,
      redacted: false,
      text_omitted: false,
    };

    const logsRes = makeLogsResponse([wordDiffLog]);
    logsRes.circuit = health.circuit;
    logsRes.breakdown = health.breakdown;
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(logsRes);
    const clearSpy = vi.spyOn(apiClient, 'clearLogs').mockResolvedValueOnce({ status: 'cleared' });

    render(
      <ToastProvider>
        <ProxyView health={health} authRevision={0} />
      </ToastProvider>,
    );

    // Live 3-step pipeline strip
    const pipeline = await screen.findByTestId('proxy-pipeline-strip');
    expect(within(pipeline).getByText(/Client → Babel Proxy 127\.0\.0\.1:8080 → Upstream/)).toBeInTheDocument();
    expect(within(pipeline).getByText('18')).toBeInTheDocument();
    expect(within(pipeline).getByText('14')).toBeInTheDocument();
    expect(within(pipeline).getByText('2/3 通道就绪')).toBeInTheDocument();
    expect(within(pipeline).getByText(/缓存命中:/)).toBeInTheDocument();

    // Interactive 3D lattice showcase (static fallback in jsdom preserves interactive=true)
    const lattice = screen.getByTestId('proxy-lattice-showcase');
    expect(lattice.querySelector('[data-lattice-interactive="true"]')).not.toBeNull();
    fireEvent.click(within(lattice).getByRole('button', { name: '放大画布' }));
    expect(within(lattice).getByRole('button', { name: '紧凑高度' })).toBeInTheDocument();

    // Expand log row and verify word-level DiffViewer tokens
    fireEvent.click(await screen.findByRole('button', { name: /2026-12-12 00:05:00/ }));
    await waitFor(() => {
      expect(document.querySelectorAll('[data-diff-token="remove"]').length).toBeGreaterThan(0);
      expect(document.querySelectorAll('[data-diff-token="add"]').length).toBeGreaterThan(0);
    });

    // Clear logs via ConfirmDialog + Toast feedback
    fireEvent.click(screen.getByRole('button', { name: '清空' }));
    const confirmDialog = await screen.findByRole('dialog', { name: '清空实时代理日志' });
    fireEvent.click(within(confirmDialog).getByRole('button', { name: '确认清空' }));
    await waitFor(() => {
      expect(clearSpy).toHaveBeenCalledTimes(1);
    });
    expect(await screen.findByText('已清空实时代理日志')).toBeInTheDocument();
  });

  it('closes ConfirmDialog when clearLogs fails so error toast is never trapped behind modal', async () => {
    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse([]));
    vi.spyOn(apiClient, 'clearLogs').mockRejectedValueOnce(new BabelApiError('HTTP 415', { status: 415 }));

    render(
      <ToastProvider>
        <ProxyView health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    fireEvent.click(await screen.findByRole('button', { name: '清空' }));
    const confirmDialog = await screen.findByRole('dialog', { name: '清空实时代理日志' });
    fireEvent.click(within(confirmDialog).getByRole('button', { name: '确认清空' }));

    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '清空实时代理日志' })).not.toBeInTheDocument();
    });
    expect(await screen.findByText('清空日志失败')).toBeInTheDocument();
  });
});
