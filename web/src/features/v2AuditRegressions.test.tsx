import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, clearBabelAuthToken } from '../api/client';
import type { CompileResp, DryRunLabResponse, HealthResponse } from '../api/types';
import App from '../App';
import { resolveInstanceContext, buildAiSetupPrompt } from '../shared/formatting/instance';
import { ToastProvider } from '../components/ui/ToastProvider';
import DryRunLabPanel from './proxy/components/DryRunLabPanel';

const ONLINE_HEALTH: HealthResponse = {
  status: 'ok',
  version: 'v2.0.0',
  compiler_status: 'ready',
  policy_mode: 'active',
  strategy_preset: 'balanced',
  circuit: { state: 'CLOSED', failures: 0, threshold: 3 },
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
  listen: {
    addr: '127.0.0.1:57306',
    mode: 'loopback',
    port: 57306,
    is_custom_port: true,
    recommended_wrap_prefix: 'babel wrap -serve 127.0.0.1:57306',
    recommended_doctor_cmd: 'babel doctor -serve 127.0.0.1:57306',
  },
};

describe('v1.8.1 / v1.9.0 / v2.0.0 Audit Regression Suite', () => {
  const originalLocation = window.location;

  beforeEach(() => {
    localStorage.clear();
    clearBabelAuthToken();
    vi.restoreAllMocks();
  });

  afterEach(() => {
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: originalLocation,
    });
  });

  it('P1-02: switches cleanly to OfflineBanner, hides stale active/CLOSED badges, disables online buttons, and reconnects', async () => {
    let serverOnline = true;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (!serverOnline) {
        throw new TypeError('Failed to fetch');
      }
      if (url.includes('/healthz')) {
        return new Response(JSON.stringify(ONLINE_HEALTH), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.includes('/api/logs')) {
        return new Response(
          JSON.stringify({
            redact_enabled: true,
            circuit: ONLINE_HEALTH.circuit,
            concurrency: ONLINE_HEALTH.concurrency,
            adaptive_concurrency: {},
            proxy_speed: ONLINE_HEALTH.proxy_speed,
            metrics: ONLINE_HEALTH.metrics,
            roi: ONLINE_HEALTH.roi,
            breakdown: ONLINE_HEALTH.breakdown,
            storage: { entries: 0, max_entries: 500, unique_bytes: 0, logical_bytes: 0, dedup_saved_bytes: 0, max_bytes: 1024, evicted_bodies: 0 },
            setup: {},
            logs: [],
            pagination: { page: 1, page_size: 20, total_logs: 0, filtered_total: 0, total_pages: 1 },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
    });

    render(<App initialTab="proxy" />);

    expect(await screen.findByText('编译正常')).toBeInTheDocument();
    expect(screen.getAllByText('熔断 CLOSED').length).toBeGreaterThanOrEqual(1);

    // Server stops -> trigger health refresh -> UI must immediately drop stale active badges
    serverOnline = false;
    await act(async () => {
      window.dispatchEvent(new CustomEvent('babel:health-refresh'));
    });

    const banner = await screen.findByTestId('offline-banner');
    expect(banner).toHaveTextContent('● 服务已断开');
    expect(banner).toHaveTextContent(/最后一次同步/);
    expect(banner).toHaveTextContent(/过期数据/);

    // Must NEVER display stale "实时编译启用" or "编译正常" or "熔断 CLOSED" while offline!
    expect(screen.queryByText('实时编译启用')).not.toBeInTheDocument();
    expect(screen.queryByText('编译正常')).not.toBeInTheDocument();
    expect(screen.queryByText('熔断 CLOSED')).not.toBeInTheDocument();

    // Online-only buttons must be disabled
    expect(screen.getByRole('button', { name: '链路测试' })).toBeDisabled();

    // Diagnostics drawer inside offline banner shows exact custom-port doctor command
    fireEvent.click(within(banner).getByRole('button', { name: '查看诊断' }));
    expect(screen.getByTestId('offline-diagnostics')).toHaveTextContent('babel doctor -serve 127.0.0.1:57306 -json');

    // Reconnect restores online state
    serverOnline = true;
    fireEvent.click(within(banner).getByRole('button', { name: '重新连接' }));
    await waitFor(() => {
      expect(screen.queryByTestId('offline-banner')).not.toBeInTheDocument();
      expect(screen.getByText('编译正常')).toBeInTheDocument();
    });
  });

  it('P1-05: preserves Compiler draft & active compile stream across tab switches without dumping prompt to localStorage, and guards unsaved Settings', async () => {
    let resolveStream!: (resp: CompileResp) => void;
    const streamPromise = new Promise<CompileResp>((res) => {
      resolveStream = res;
    });

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        return new Response(JSON.stringify(ONLINE_HEALTH), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.includes('/api/domains')) {
        return new Response(JSON.stringify({ status: 'ok', count: 0, domains: [], public_symbols: [] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.includes('/api/savings')) {
        return new Response(
          JSON.stringify({
            range: '24h',
            step_seconds: 3600,
            start: 0,
            end: 0,
            points: [],
            totals: { orig_tokens: 0, saved_tokens: 0, ratio_pct: 0, proxy_saved: 0, compile_saved: 0, dry_run_orig: 0, dry_run_saved: 0, events: 0 },
            note: '',
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.includes('/api/config')) {
        return new Response(
          JSON.stringify({
            active_profile: 'main',
            config_path: '~/.babel_config.json',
            cache_path: '~/.babel_cache.json',
            cache_count: 0,
            cache_bytes: 0,
            profiles: { main: { name: 'main', model: 'deepseek-chat', has_api_key: true } },
            token_encodings: ['estimate'],
            validation_modes: ['compare'],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
    });

    const streamSpy = vi.spyOn(apiClient, 'compileStream').mockImplementation((_req, callbacks) => {
      callbacks?.onStage?.('generating', { stage: 'generating' });
      callbacks?.onDelta?.('streaming-partial-dsl', false);
      return streamPromise;
    });

    render(<App initialTab="compiler" />);

    const secretDraft = 'Sensitive draft prompt with 25+ chars preserved in memory only';
    const input = await screen.findByLabelText('原文 Prompt');
    fireEvent.change(input, { target: { value: secretDraft } });

    // Start compile stream, then immediately switch tab to Insights mid-flight!
    fireEvent.click(screen.getByRole('button', { name: '编译' }));
    await waitFor(() => {
      expect(streamSpy).toHaveBeenCalledTimes(1);
    });

    fireEvent.click(screen.getByRole('tab', { name: '节省看板' }));
    expect(await screen.findByRole('heading', { name: '节省看板' })).toBeInTheDocument();

    // Complete stream while user is on Insights tab
    await act(async () => {
      resolveStream({
        compiled: '∀preserved_dsl_output',
        dialect: 'babel',
        cache_hit: false,
        strategy: 'llm_compile',
        elapsed_ms: 310,
        validation: { status: 'passed', method: 'local_checks', policy_version: 'v2', issues: [] },
        stats: {
          original_chars: 62,
          compiled_chars: 21,
          original_tokens: 40,
          compiled_tokens: 15,
          compression_ratio: '62.5%',
          measurement_kind: 'exact',
          measurement_source: 'test',
          measurement_scope: 'text',
          measurement_encoding: 'o200k_base',
          measurement_version: '1',
        },
      });
      await Promise.resolve();
    });

    // Switch back to Compiler -> BOTH draft prompt AND completed output are preserved!
    fireEvent.click(screen.getByRole('tab', { name: '提示词编译' }));
    expect(((await screen.findByLabelText('原文 Prompt')) as HTMLTextAreaElement).value).toBe(secretDraft);
    expect((screen.getByLabelText('Babel 语义图输出') as HTMLTextAreaElement).value).toBe('∀preserved_dsl_output');

    // Verify full user prompt was NEVER dumped to localStorage!
    expect(JSON.stringify(localStorage)).not.toContain(secretDraft);

    // Explicit "清空工作区" resets draft & output
    fireEvent.click(screen.getByRole('button', { name: '清空工作区' }));
    expect((screen.getByLabelText('原文 Prompt') as HTMLTextAreaElement).value).toBe('');
    expect((screen.getByLabelText('Babel 语义图输出') as HTMLTextAreaElement).value).toBe('');

    // Settings unsaved navigation guard
    fireEvent.click(screen.getByRole('tab', { name: '设置' }));
    const modelInput = await screen.findByLabelText('编译模型名称');
    fireEvent.change(modelInput, { target: { value: 'unsaved-custom-model' } });

    // Attempting to leave Settings triggers ConfirmDialog
    fireEvent.click(screen.getByRole('tab', { name: '节省看板' }));
    const guardDialog = await screen.findByRole('dialog', { name: '离开设置页？当前有未保存的更改' });
    fireEvent.click(within(guardDialog).getByRole('button', { name: '留在设置页' }));
    expect(screen.getByRole('heading', { name: '方案与上游设置' })).toBeInTheDocument();

    // Confirming "保留草稿并离开" navigates and retains draft on return
    fireEvent.click(screen.getByRole('tab', { name: '节省看板' }));
    const guardDialog2 = await screen.findByRole('dialog', { name: '离开设置页？当前有未保存的更改' });
    fireEvent.click(within(guardDialog2).getByRole('button', { name: '保留草稿并离开' }));
    expect(await screen.findByRole('heading', { name: '节省看板' })).toBeInTheDocument();

    fireEvent.click(screen.getByRole('tab', { name: /设置.*存在未保存更改/ }));
    expect(((await screen.findByLabelText('编译模型名称')) as HTMLInputElement).value).toBe('unsaved-custom-model');
  });

  it('P1-04: generates consistent custom-port -serve commands across wrap, doctor, and AI prompt', () => {
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: {
        protocol: 'http:',
        host: '127.0.0.1:57306',
        origin: 'http://127.0.0.1:57306',
      },
    });

    const ctx = resolveInstanceContext(ONLINE_HEALTH);
    expect(ctx.isCustomPort).toBe(true);
    expect(ctx.topology).toBe('local_custom_port');
    expect(ctx.claudeWrapCmd).toBe('babel wrap -serve 127.0.0.1:57306 -- claude');
    expect(ctx.codexWrapCmd).toBe('babel wrap -serve 127.0.0.1:57306 -- codex');
    expect(ctx.geminiWrapCmd).toBe('babel wrap -serve 127.0.0.1:57306 -- gemini');
    expect(ctx.doctorCmd).toBe('babel doctor -serve 127.0.0.1:57306');

    const prompt = buildAiSetupPrompt('claude', ctx);
    expect(prompt).toContain('babel wrap -serve 127.0.0.1:57306 -- claude');
    expect(prompt).toContain('babel doctor -serve 127.0.0.1:57306 -json');
    expect(prompt).toContain('http://127.0.0.1:57306');

    // Default loopback 8080 uses concise wrap command without redundant -serve flag
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { protocol: 'http:', host: '127.0.0.1:8080', origin: 'http://127.0.0.1:8080' },
    });
    const defaultCtx = resolveInstanceContext({
      ...ONLINE_HEALTH,
      listen: {
        addr: '127.0.0.1:8080',
        mode: 'loopback',
        port: 8080,
        is_custom_port: false,
        recommended_wrap_prefix: 'babel wrap',
        recommended_doctor_cmd: 'babel doctor',
      },
    });
    expect(defaultCtx.isCustomPort).toBe(false);
    expect(defaultCtx.topology).toBe('local_default');
    expect(defaultCtx.claudeWrapCmd).toBe('babel wrap -- claude');

    // LAN remote access surfaces ANTHROPIC_BASE_URL / OPENAI_BASE_URL and warns about LAN topology
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { protocol: 'http:', host: '192.168.1.50:18080', origin: 'http://192.168.1.50:18080' },
    });
    const lanCtx = resolveInstanceContext({
      ...ONLINE_HEALTH,
      listen: {
        addr: '0.0.0.0:18080',
        mode: 'lan',
        port: 18080,
        is_custom_port: true,
        recommended_wrap_prefix: 'babel wrap -serve 127.0.0.1:18080',
        recommended_doctor_cmd: 'babel doctor -serve 127.0.0.1:18080',
      },
    });
    expect(lanCtx.topology).toBe('lan_remote');
    expect(lanCtx.origin).toBe('http://192.168.1.50:18080');
    expect(lanCtx.openaiBase).toBe('http://192.168.1.50:18080/v1');

    // HTTPS reverse proxy topology
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { protocol: 'https:', host: 'babel.example.com', origin: 'https://babel.example.com' },
    });
    const proxyCtx = resolveInstanceContext(null);
    expect(proxyCtx.topology).toBe('reverse_proxy');
    expect(proxyCtx.origin).toBe('https://babel.example.com');
  });

  it('v2.0.0 Low-Power Mode toggle updates document attribute, persists preference, and disables interactive 3D', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        return new Response(JSON.stringify(ONLINE_HEALTH), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.includes('/api/logs')) {
        return new Response(
          JSON.stringify({
            redact_enabled: true,
            circuit: ONLINE_HEALTH.circuit,
            concurrency: ONLINE_HEALTH.concurrency,
            adaptive_concurrency: {},
            proxy_speed: ONLINE_HEALTH.proxy_speed,
            metrics: ONLINE_HEALTH.metrics,
            roi: ONLINE_HEALTH.roi,
            breakdown: ONLINE_HEALTH.breakdown,
            storage: { entries: 0, max_entries: 500, unique_bytes: 0, logical_bytes: 0, dedup_saved_bytes: 0, max_bytes: 1024, evicted_bodies: 0 },
            setup: {},
            logs: [],
            pagination: { page: 1, page_size: 20, total_logs: 0, filtered_total: 0, total_pages: 1 },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
    });

    render(<App initialTab="proxy" />);

    const toggle = await screen.findByRole('button', { name: '切换低功耗模式' });
    expect(toggle).toHaveAttribute('aria-pressed', 'false');
    expect(document.documentElement.dataset.lowPower).toBe('false');

    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-pressed', 'true');
    expect(document.documentElement.dataset.lowPower).toBe('true');
    expect(localStorage.getItem('babel_low_power_mode')).toBe('1');

    // Expand 3D lattice showcase while in Low-Power Mode -> interactive 3D toggle must be disabled
    fireEvent.click(await screen.findByRole('button', { name: '展开压缩拓扑' }));
    expect(screen.getByRole('button', { name: '启用交互式 3D' })).toBeDisabled();
  });

  it('v2.0.0 Dry-Run Lab renders elapsed stats, 3-strategy comparison, samples, and lab actions', async () => {
    const labData: DryRunLabResponse = {
      active: true,
      session_id: 'dry-1',
      started_at: '2026-12-13T10:00:00Z',
      elapsed_sec: 8280,
      observed_requests: 186,
      would_adopt_requests: 112,
      total_orig_tokens: 1728000,
      potential_saved_tokens: 428620,
      potential_savings_rate_pct: 24.8,
      estimated_compiler_cost_usd: 0.13,
      estimated_net_saved_usd: 1.15,
      note: '实验测算结果',
      strategy_comparison: [
        { strategy: 'local_only', label: '本地压缩', potential_saved_tokens: 214000, potential_savings_rate_pct: 12.4, estimated_overhead: 'low', estimated_compiler_cost_usd: 0 },
        { strategy: 'balanced', label: '平衡模式', potential_saved_tokens: 428620, potential_savings_rate_pct: 24.8, estimated_overhead: 'medium', estimated_compiler_cost_usd: 0.13 },
        { strategy: 'deep', label: '深度压缩', potential_saved_tokens: 625000, potential_savings_rate_pct: 36.2, estimated_overhead: 'high', estimated_compiler_cost_usd: 0.34 },
      ],
      recent_samples: [
        {
          id: 'smp-1',
          timestamp: '14:20:01',
          protocol: 'anthropic',
          client_name: 'Claude Code',
          orig_tokens: 8000,
          candidate_tokens: 5600,
          potential_saved_tokens: 2400,
          savings_pct: 30.0,
          local_saved_tokens: 900,
          reason_code: 'dry_run',
          reason_label: 'Dry-Run 观察模式',
        },
      ],
    };

    vi.spyOn(apiClient, 'getDryRunLab').mockResolvedValue(labData);
    const mutateSpy = vi.spyOn(apiClient, 'mutateDryRunLab').mockResolvedValue({
      status: 'ok',
      lab: { ...labData, active: false },
      proxy_speed: ONLINE_HEALTH.proxy_speed,
    });

    render(
      <ToastProvider>
        <DryRunLabPanel authRevision={0} />
      </ToastProvider>,
    );

    const panel = await screen.findByTestId('dry-run-lab-panel');
    expect(await within(panel).findByText('2h 18m')).toBeInTheDocument();
    expect(within(panel).getAllByText('428,620').length).toBeGreaterThanOrEqual(1);
    expect(within(panel).getAllByText('24.8%').length).toBeGreaterThanOrEqual(2);
    expect(within(panel).getByText('本地压缩')).toBeInTheDocument();
    expect(within(panel).getByText('深度压缩')).toBeInTheDocument();
    expect(within(panel).getByText(/不计入已实现节省/)).toBeInTheDocument();

    // Open samples
    fireEvent.click(within(panel).getByRole('button', { name: /查看样本/ }));
    expect(within(panel).getByText('Claude Code')).toBeInTheDocument();

    // Click 启用压缩
    fireEvent.click(within(panel).getByRole('button', { name: '启用压缩' }));
    await waitFor(() => {
      expect(mutateSpy).toHaveBeenCalledWith({ action: 'enable_compression' });
    });
  });
});
