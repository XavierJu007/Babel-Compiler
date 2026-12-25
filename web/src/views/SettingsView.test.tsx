import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, clearBabelAuthToken } from '../api/client';
import type { ConfigResponse, HealthResponse } from '../api/types';
import { ToastProvider } from '../components/ui/ToastProvider';
import SettingsView from './SettingsView';

const MOCK_HEALTH = null as HealthResponse | null;

const BASE_CONFIG: ConfigResponse = {
  active_profile: 'main',
  config_path: '/Users/demo/.babel_config.json',
  cache_path: '/Users/demo/.babel_cache.json',
  cache_count: 14,
  cache_bytes: 24576,
  token_encodings: ['estimate', 'cl100k_base', 'o200k_base'],
  validation_modes: ['compare', 'blind'],
  profiles: {
    main: {
      name: 'main',
      api_key_masked: 'sk-***1234',
      has_api_key: true,
      base_url: 'https://api.openai.com/v1/chat/completions',
      model: 'gpt-4o-mini',
      upstream_url: '',
      upstream_openai: 'https://api.openai.com/v1',
      upstream_anthropic: 'https://api.anthropic.com',
      upstream_gemini: 'https://generativelanguage.googleapis.com',
      token_encoding: 'o200k_base',
      validation_mode: 'blind',
      reader_profile: 'unkeyed-reader',
      audit_profile: 'deleted-auditor',
      fallback_profile: 'main', // Self-loop from legacy/hand-edited config
      disable_thinking: false,
      reasoning_effort: 'low',
      compiler_input_usd_per_1m: 0.15,
      compiler_output_usd_per_1m: 0.6,
      consumer_input_usd_per_1m: 3.0,
      cache_read_discount: 0.9,
      strategy_preset: 'balanced',
    },
    'unkeyed-reader': {
      name: 'unkeyed-reader',
      api_key_masked: '',
      has_api_key: false,
      base_url: 'http://127.0.0.1:11434/v1/chat/completions',
      model: 'qwen2.5:7b',
      upstream_url: '',
      upstream_openai: '',
      upstream_anthropic: '',
      upstream_gemini: '',
      token_encoding: 'estimate',
      validation_mode: 'compare',
      reader_profile: '',
      audit_profile: '',
      fallback_profile: '',
      disable_thinking: false,
      reasoning_effort: '',
      compiler_input_usd_per_1m: 0,
      compiler_output_usd_per_1m: 0,
      consumer_input_usd_per_1m: 0,
      cache_read_discount: 0,
      strategy_preset: 'local_only',
    },
    'healthy-backup': {
      name: 'healthy-backup',
      api_key_masked: 'sk-***9999',
      has_api_key: true,
      base_url: 'https://api.deepseek.com/chat/completions',
      model: 'deepseek-chat',
      upstream_url: '',
      upstream_openai: '',
      upstream_anthropic: '',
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
      consumer_input_usd_per_1m: 3.0,
      cache_read_discount: 0.9,
      strategy_preset: 'balanced',
    },
  },
};

describe('SettingsView', () => {
  beforeEach(() => {
    localStorage.clear();
    clearBabelAuthToken();
    document.documentElement.removeAttribute('data-theme');
    vi.restoreAllMocks();
    vi.spyOn(apiClient, 'getGuardrails').mockResolvedValue({
      guardrails: {
        loop_detection_enabled: true,
        loop_threshold: 4,
        loop_window_seconds: 300,
        loop_hard_stop: false,
        hourly_budget_usd: 0,
        daily_budget_usd: 0,
        budget_hard_stop: false,
      },
      tier_routing: {
        enabled: false,
        fast_model: '',
        fast_upstream_url: '',
        max_prompt_tokens: 1200,
        skip_if_tools_used: true,
      },
      hourly_spend_usd: 0,
      daily_spend_usd: 0,
      alerts_total: 0,
      recent_alerts: [],
    });
    vi.spyOn(apiClient, 'getRules').mockResolvedValue({
      workspace_dir: '/workspace/demo',
      rules_loaded: false,
      ignore_loaded: false,
      preserve_paths: [],
      ignore_patterns: [],
      rules: [],
    });
  });

  it('organizes 7 progressive-disclosure sections with 4 strategy presets and advanced collapsed by default', async () => {
    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(BASE_CONFIG);

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);

    // All 7 section headings exist
    expect(await screen.findByRole('heading', { name: '接入与上游' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: '编译模型' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: '压缩策略' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: '校验与回退' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: '成本与计量' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: '数据与缓存' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: '高级设置' })).toBeInTheDocument();

    // Strategy presets use native radio inputs without duplicate (推荐) text and show code-block dedup parity
    expect(screen.getByRole('radio', { name: /仅本地压缩/ })).toBeInTheDocument();
    expect(screen.getByRole('radio', { name: /极速模式/ })).toBeInTheDocument();
    const balancedRadio = screen.getByRole('radio', { name: /平衡模式/ });
    expect(balancedRadio).toBeChecked();
    expect(screen.queryByText('平衡模式（推荐）')).not.toBeInTheDocument();
    expect(screen.getByRole('radio', { name: /自定义模式/ })).toBeInTheDocument();

    const dataSummary = screen.getByTestId('data-handling-summary');
    expect(dataSummary).toHaveTextContent('当前配置的数据处理摘要');
    expect(dataSummary).toHaveTextContent('重复代码块去重');
    expect(dataSummary).toHaveTextContent('已开启（无损引用折叠）');
    expect(dataSummary).toHaveTextContent('主写入实例');

    // Selecting native radio preset updates checked state and Data Handling Summary
    fireEvent.click(screen.getByRole('radio', { name: /仅本地压缩/ }));
    expect(screen.getByRole('radio', { name: /仅本地压缩/ })).toBeChecked();
    expect(screen.getByTestId('data-handling-summary')).toHaveTextContent('已关闭（零外部编译）');

    // Advanced section is collapsed by default
    expect(screen.queryByLabelText('推理深度上限')).not.toBeInTheDocument();

    // Selecting 自定义模式 expands advanced parameters cleanly
    fireEvent.click(screen.getByRole('radio', { name: /自定义模式/ }));
    expect(screen.getByLabelText('推理深度上限')).toBeInTheDocument();
  });

  it('prevents self-loop fallback_profile and warns on missing or unkeyed linked profiles', async () => {
    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(BASE_CONFIG);

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);

    await waitFor(() => {
      expect(screen.getByText(/检测到已保存配置存在自循环 fallback_profile/)).toBeInTheDocument();
    });

    const fallbackSelect = screen.getByLabelText('备用溢出方案') as HTMLSelectElement;
    const optionValues = Array.from(fallbackSelect.options).map((o) => o.value);
    expect(optionValues).not.toContain('main');
    expect(optionValues).toContain('healthy-backup');
    expect(fallbackSelect.value).toBe('');

    expect(screen.getByText(/独立审计方案 \[deleted-auditor\] 当前不可用/)).toBeInTheDocument();
    expect(screen.getByText(/盲读阅读器方案 \[unkeyed-reader\] 尚未配置 API Key/)).toBeInTheDocument();
  });

  it('resets stale placeholder, API key, reasoning_effort, and linked fields when applying a provider preset', async () => {
    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(BASE_CONFIG);

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);

    await waitFor(() => {
      expect(screen.getByLabelText('API Key')).toHaveAttribute('placeholder', expect.stringContaining('sk-***1234'));
    });

    // Expand advanced so reasoning_effort is observable
    fireEvent.click(screen.getByRole('button', { name: /高级设置/ }));

    const apiKeyInput = screen.getByLabelText('API Key') as HTMLInputElement;
    fireEvent.change(apiKeyInput, { target: { value: 'sk-old-secret' } });

    fireEvent.click(screen.getByRole('button', { name: 'DeepSeek' }));

    expect((screen.getByLabelText('编译接口 URL') as HTMLInputElement).value).toBe(
      'https://api.deepseek.com/chat/completions',
    );
    expect((screen.getByLabelText('编译模型名称') as HTMLInputElement).value).toBe('deepseek-chat');
    expect(apiKeyInput.value).toBe('');
    expect(apiKeyInput.placeholder).not.toContain('sk-***1234');
    expect((screen.getByLabelText('推理深度上限') as HTMLSelectElement).value).toBe('');
    expect((screen.getByLabelText('备用溢出方案') as HTMLSelectElement).value).toBe('');
    expect((screen.getByLabelText('独立审计方案') as HTMLSelectElement).value).toBe('');
    expect((screen.getByLabelText('盲读阅读器方案') as HTMLSelectElement).value).toBe('');
  });

  it('disables submit buttons in-flight and preserves dirty state if post-save verification fails', async () => {
    let resolveSave!: () => void;
    const savePromise = new Promise<{ status: string }>((res) => {
      resolveSave = () => res({ status: 'ok' });
    });

    const getSpy = vi
      .spyOn(apiClient, 'getConfig')
      .mockResolvedValueOnce(BASE_CONFIG)
      .mockRejectedValueOnce(new Error('回读网络超时'));
    const saveSpy = vi.spyOn(apiClient, 'saveConfig').mockReturnValueOnce(savePromise);

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: '保存配置' })).toBeInTheDocument();
    });

    fireEvent.change(screen.getByLabelText('编译模型名称'), { target: { value: 'gpt-4.1-mini' } });
    expect(screen.getByText('有未保存更改')).toBeInTheDocument();

    const saveBtn = screen.getByRole('button', { name: '保存配置' });
    const headerSaveBtn = screen.getByRole('button', { name: '保存并激活方案' });
    fireEvent.click(saveBtn);

    expect(saveBtn).toBeDisabled();
    expect(headerSaveBtn).toBeDisabled();

    resolveSave();

    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(1);
      expect(getSpy).toHaveBeenCalledTimes(2);
      expect(screen.getByText(/回读验证失败：回读网络超时/)).toBeInTheDocument();
    });

    expect(screen.getByText('有未保存更改')).toBeInTheDocument();
  });

  it('runs decoupled Upstream and Compiler tests, switches themes, and manages sessionStorage auth token', async () => {
    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(BASE_CONFIG);
    const compilerSpy = vi.spyOn(apiClient, 'testCompiler').mockResolvedValue({
      ok: true,
      test_kind: 'compiler',
      detail: '200 OK',
      latency_ms: 85,
      status_code: 200,
      target_url: 'https://api.openai.com/v1/chat/completions',
      model: 'gpt-4o-mini',
    });
    const upstreamSpy = vi.spyOn(apiClient, 'testUpstream').mockResolvedValue({
      ok: true,
      test_kind: 'upstream',
      protocol: 'anthropic',
      configured: true,
      reachable: true,
      auth_checked: false,
      status_code: 200,
      latency_ms: 42,
      target_url: 'https://api.anthropic.com',
      detail: '上游可达',
    });

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: '测试编译器' })).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: '测试编译器' }));
    await waitFor(() => {
      expect(compilerSpy).toHaveBeenCalledTimes(1);
      expect(screen.getByText(/连接正常：200 OK/)).toBeInTheDocument();
      expect(screen.getByText(/85 ms/)).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: '测试 anthropic 上游连接' }));
    await waitFor(() => {
      expect(upstreamSpy).toHaveBeenCalledWith(
        expect.objectContaining({ protocol: 'anthropic', upstream_url: 'https://api.anthropic.com' }),
      );
      expect(screen.getByText(/anthropic 上游连通正常：上游可达/)).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: '浅色 light' }));
    expect(document.documentElement.getAttribute('data-theme')).toBe('light');
    expect(localStorage.getItem('babel_theme')).toBe('light');

    const tokenInput = screen.getByLabelText('会话 BABEL_AUTH_TOKEN');
    fireEvent.change(tokenInput, { target: { value: 'tok-xyz' } });
    fireEvent.click(screen.getByRole('button', { name: '应用凭据' }));
    await waitFor(() => {
      expect(sessionStorage.getItem('babel_auth_token')).toBe('tok-xyz');
      expect(screen.getByText(/已将 BABEL_AUTH_TOKEN 写入当前会话/)).toBeInTheDocument();
    });
  });

  it('replaces all 5 window.confirm prompts with ConfirmDialog and dispatches ToastProvider notifications', async () => {
    const windowConfirmSpy = vi.spyOn(window, 'confirm');
    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(BASE_CONFIG);
    const saveSpy = vi.spyOn(apiClient, 'saveConfig').mockResolvedValue({
      status: 'ok',
      cleared_entries: 14,
      cache_count: 0,
      cache_bytes: 0,
    });
    const shutdownSpy = vi.spyOn(apiClient, 'shutdown').mockResolvedValue({ status: 'shutting_down' });

    const onRefreshHealth = vi.fn();
    render(
      <ToastProvider>
        <SettingsView health={MOCK_HEALTH} authRevision={0} onRefreshHealth={onRefreshHealth} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByLabelText('编译模型名称')).toBeInTheDocument();
    });

    // Expand 高级设置 for profile CRUD & shutdown
    fireEvent.click(screen.getByRole('button', { name: /高级设置/ }));

    fireEvent.change(screen.getByLabelText('编译模型名称'), { target: { value: 'dirty-model' } });

    const clickDialogButton = (label: string) => {
      const dialog = screen.getByRole('dialog');
      fireEvent.click(within(dialog).getByRole('button', { name: label }));
    };

    const clickButtonText = (label: string) => {
      const btn = screen.getByText(label).closest('button');
      expect(btn).not.toBeNull();
      fireEvent.click(btn!);
    };

    // 1) Switch dirty profile -> ConfirmDialog -> cancel keeps dirty draft
    fireEvent.change(screen.getByLabelText('选择已有方案'), { target: { value: 'healthy-backup' } });
    expect(screen.getByText('放弃修改并切换到方案 [healthy-backup]？')).toBeInTheDocument();
    clickDialogButton('保留编辑');
    expect((screen.getByLabelText('编译模型名称') as HTMLInputElement).value).toBe('dirty-model');

    // 2) Create new dirty profile -> ConfirmDialog -> confirm creates draft & toast
    clickButtonText('新建方案');
    expect(screen.getByText('放弃修改并新建方案？')).toBeInTheDocument();
    clickDialogButton('放弃并继续');
    await waitFor(() => {
      expect(screen.getByText(/已创建新方案草稿/)).toBeInTheDocument();
    });

    fireEvent.change(screen.getByLabelText('选择已有方案'), { target: { value: 'healthy-backup' } });
    clickDialogButton('放弃并继续');
    await waitFor(() => {
      expect(screen.getByText('已切换到方案 [healthy-backup]')).toBeInTheDocument();
    });

    // 3) Delete profile -> ConfirmDialog
    clickButtonText('删除方案');
    expect(screen.getByText('删除配置方案 [healthy-backup]？')).toBeInTheDocument();
    clickDialogButton('确认删除');
    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledWith({ action: 'delete', profile_name: 'healthy-backup' });
      expect(screen.getByText('已删除方案 [healthy-backup]')).toBeInTheDocument();
    });

    // 4) Clear cache -> ConfirmDialog
    clickButtonText('清空缓存');
    expect(screen.getByText('清空本地编译与校验缓存？')).toBeInTheDocument();
    clickDialogButton('确认清空');
    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledWith({ action: 'clear_cache' });
      expect(screen.getByText('已清空本地缓存')).toBeInTheDocument();
    });

    // 5) Shutdown service -> ConfirmDialog
    clickButtonText('关闭服务');
    expect(screen.getByText('停止本机 Babel 服务与透明代理？')).toBeInTheDocument();
    clickDialogButton('确认停止服务');
    await waitFor(() => {
      expect(shutdownSpy).toHaveBeenCalledTimes(1);
      expect(screen.getByText('已发送停止服务指令')).toBeInTheDocument();
    });

    expect(windowConfirmSpy).not.toHaveBeenCalled();
  }, 15000);

  it('filters default/preset:* entries from 16-key override_sources and reflects enable_code_block_dedup + update_check (UI-1, UI-8)', async () => {
    const full16OverrideSources: Record<string, string> = {
      dry_run: 'default',
      proxy_mode: 'default',
      local_fast_path: 'preset:balanced',
      async_warmup: 'preset:balanced',
      skip_cache_control: 'preset:balanced',
      compress_developer: 'default',
      compress_tool_results: 'preset:balanced',
      auto_repair_literals: 'preset:balanced',
      compress_tool_descriptions: 'preset:balanced',
      tool_result_distill: 'preset:balanced',
      enable_code_block_dedup: 'preset:balanced',
      compile_budget: 'preset:balanced',
      warmup_user_min_hits: 'default',
      min_runes: 'default',
      skip_non_prose: 'default',
      tool_result_keep_recent: 'default',
    };

    const effectivePolicy: ConfigResponse['effective_policy'] = {
      dry_run: false,
      proxy_mode: 'active',
      validation_cache_ttl: '10m',
      negative_cache_ttl: '2m',
      compile_budget: '5s',
      async_warmup: true,
      skip_cache_control: true,
      validation_cache_persist: true,
      compress_developer: false,
      compress_tool_results: true,
      auto_repair_literals: true,
      compress_tool_descriptions: false,
      tool_result_distill: 'epoch',
      enable_code_block_dedup: true,
      warmup_user_min_hits: 2,
      min_runes: 150,
      skip_non_prose: true,
      local_fast_path: true,
      warmup_workers: 4,
      default_domains: [],
      tool_result_keep_recent: 2,
    };

    vi.spyOn(apiClient, 'getConfig').mockResolvedValueOnce({
      ...BASE_CONFIG,
      configured_preset: 'balanced',
      effective_preset: 'balanced',
      policy_revision: 3,
      effective_policy: effectivePolicy,
      override_sources: full16OverrideSources,
    });

    const healthWithUpdate = {
      status: 'ok',
      version: 'v2.3.0',
      update_check: { latest_version: 'v2.4.0', update_available: true, checked_at: '2026-12-17T08:00:00Z' },
    } as HealthResponse;

    const { unmount } = render(<SettingsView health={healthWithUpdate} authRevision={0} />);

    const summary = await screen.findByTestId('effective-policy-summary');
    expect(summary).toHaveTextContent('配置预设：平衡模式');
    expect(summary).toHaveTextContent('代码去重：开');
    expect(summary).not.toHaveTextContent(/存在 \d+ 项覆盖/);
    expect(summary).not.toHaveTextContent('参数覆盖来源：');
    expect(screen.getByTestId('settings-update-hint')).toHaveTextContent('可升级至 v2.4.0 · babel upgrade');

    unmount();

    // Now test 1 real env override alongside 15 default/preset:* keys
    vi.spyOn(apiClient, 'getConfig').mockResolvedValueOnce({
      ...BASE_CONFIG,
      configured_preset: 'balanced',
      effective_preset: 'custom',
      policy_revision: 4,
      effective_policy: { ...effectivePolicy, enable_code_block_dedup: false },
      override_sources: {
        ...full16OverrideSources,
        enable_code_block_dedup: 'env:BABEL_PROXY_ENABLE_CODE_BLOCK_DEDUP',
      },
    });

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);
    const overriddenSummary = await screen.findByTestId('effective-policy-summary');
    expect(overriddenSummary).toHaveTextContent('存在 1 项覆盖');
    expect(overriddenSummary).toHaveTextContent('代码去重：关');
    expect(overriddenSummary).toHaveTextContent('enable_code_block_dedup ← env:BABEL_PROXY_ENABLE_CODE_BLOCK_DEDUP');
    expect(overriddenSummary).not.toHaveTextContent('preset:balanced');
    expect(screen.getByTestId('data-handling-summary')).toHaveTextContent('重复代码块去重');
    expect(screen.getByTestId('data-handling-summary')).toHaveTextContent('已关闭');
  });

  it('manages v2.7 policy controls (MCP slimming, adaptive budget validation, opt-in no-cache relay switch) and applies via update_policy', async () => {
    const v27EffectivePolicy: NonNullable<ConfigResponse['effective_policy']> = {
      dry_run: false,
      proxy_mode: 'active',
      validation_cache_ttl: '10m',
      negative_cache_ttl: '2m',
      compile_budget: '5s',
      async_warmup: true,
      skip_cache_control: true,
      validation_cache_persist: true,
      compress_developer: false,
      compress_tool_results: true,
      auto_repair_literals: true,
      compress_tool_descriptions: false,
      tool_result_distill: 'epoch',
      enable_code_block_dedup: true,
      slim_tool_descriptions: true,
      adaptive_budget_tokens: 48000,
      bypass_prefix_cache_guard: false,
      warmup_user_min_hits: 2,
      min_runes: 150,
      skip_non_prose: true,
      local_fast_path: true,
      warmup_workers: 4,
      default_domains: [],
      tool_result_keep_recent: 2,
    };

    vi.spyOn(apiClient, 'getConfig').mockResolvedValueOnce({
      ...BASE_CONFIG,
      configured_preset: 'balanced',
      effective_preset: 'balanced',
      policy_revision: 11,
      effective_policy: v27EffectivePolicy,
      override_sources: {
        slim_tool_descriptions: 'preset:balanced',
        adaptive_budget_tokens: 'preset:balanced',
        bypass_prefix_cache_guard: 'default',
      },
    });

    const postLogSpy = vi.spyOn(apiClient, 'postLogAction').mockResolvedValueOnce({
      status: 'ok',
      redact_enabled: true,
      circuit: { state: 'CLOSED' },
      proxy_speed: {
        ...v27EffectivePolicy,
        slim_tool_descriptions: false,
        adaptive_budget_tokens: 64000,
        bypass_prefix_cache_guard: true,
      },
      effective_policy: {
        ...v27EffectivePolicy,
        slim_tool_descriptions: false,
        adaptive_budget_tokens: 64000,
        bypass_prefix_cache_guard: true,
      },
      override_sources: {
        slim_tool_descriptions: 'runtime_api',
        adaptive_budget_tokens: 'runtime_api',
        bypass_prefix_cache_guard: 'runtime_api',
      },
      policy_revision: 12,
    });

    render(
      <ToastProvider>
        <SettingsView health={MOCK_HEALTH} authRevision={0} />
      </ToastProvider>,
    );

    const policyPanel = await screen.findByTestId('proxy-policy-controls');
    const slimCheckbox = screen.getByLabelText('确定性 MCP 工具描述精简') as HTMLInputElement;
    const budgetInput = screen.getByLabelText('自适应上下文预算阈值') as HTMLInputElement;
    const bypassCheckbox = screen.getByLabelText('无缓存中转站模式') as HTMLInputElement;
    const applyBtn = screen.getByRole('button', { name: '立即应用策略' });

    // Initial hydrated state from effective_policy
    expect(slimCheckbox.checked).toBe(true);
    expect(budgetInput.value).toBe('48000');
    expect(bypassCheckbox.checked).toBe(false);
    expect(applyBtn).toBeDisabled();
    expect(screen.queryByTestId('bypass-cache-guard-warning')).not.toBeInTheDocument();

    const summaryBefore = screen.getByTestId('effective-policy-summary');
    expect(summaryBefore).toHaveTextContent('MCP 描述精简：开');
    expect(summaryBefore).toHaveTextContent('自适应预算：48,000 tok');
    expect(summaryBefore).toHaveTextContent('缓存前缀保护：开');

    // Out-of-range adaptive budget (e.g. 4000 < 8000) shows error and disables apply
    fireEvent.change(budgetInput, { target: { value: '4000' } });
    expect(screen.getByTestId('adaptive-budget-error')).toHaveTextContent('8,000');
    expect(applyBtn).toBeDisabled();

    // Above max (1500000 > 1000000) also rejected
    fireEvent.change(budgetInput, { target: { value: '1500000' } });
    expect(screen.getByTestId('adaptive-budget-error')).toBeInTheDocument();
    expect(applyBtn).toBeDisabled();

    // Quick preset button 64K sets valid value and enables apply
    fireEvent.click(screen.getByRole('button', { name: '64K' }));
    expect(budgetInput.value).toBe('64000');
    expect(screen.queryByTestId('adaptive-budget-error')).not.toBeInTheDocument();
    expect(applyBtn).not.toBeDisabled();

    // Toggle MCP slimming off and opt-in bypass_prefix_cache_guard on
    fireEvent.click(slimCheckbox);
    fireEvent.click(bypassCheckbox);
    expect(slimCheckbox.checked).toBe(false);
    expect(bypassCheckbox.checked).toBe(true);
    expect(screen.getByTestId('bypass-cache-guard-warning')).toHaveTextContent('X-Babel-Cache-Guard: bypassed');
    expect(policyPanel).toHaveTextContent('待应用');

    // Click apply -> sends update_policy with CAS expected_policy_revision
    fireEvent.click(applyBtn);
    await waitFor(() => {
      expect(postLogSpy).toHaveBeenCalledWith({
        action: 'update_policy',
        slim_tool_descriptions: false,
        adaptive_budget_tokens: 64000,
        bypass_prefix_cache_guard: true,
        expected_policy_revision: 11,
      });
    });

    await waitFor(() => {
      const summaryAfter = screen.getByTestId('effective-policy-summary');
      expect(summaryAfter).toHaveTextContent('MCP 描述精简：关');
      expect(summaryAfter).toHaveTextContent('自适应预算：64,000 tok');
      expect(summaryAfter).toHaveTextContent('缓存前缀保护：已绕过（无缓存中转）');
      expect(summaryAfter).toHaveTextContent('策略版本 rev #12');
      expect(summaryAfter).toHaveTextContent('存在 3 项覆盖');
    });

    // Runtime API overrides are consolidated in EffectivePolicySummary, never duplicated 3x per row
    expect(policyPanel).not.toHaveTextContent('覆盖：runtime_api');
    const policyHeading = screen.getByRole('heading', { level: 3, name: /运行时精细策略开关/ });
    expect(policyHeading.className).toContain('text-balance');

    // Switching preset radio to local_only previews local_only defaults (slim=false, budget=0, bypass=false)
    fireEvent.click(screen.getByRole('radio', { name: /仅本地压缩/ }));
    expect(slimCheckbox.checked).toBe(false);
    expect(budgetInput.value).toBe('0');
    expect(bypassCheckbox.checked).toBe(false);
  });

  it('keeps per-row override badges only for external env/cli sources and wraps long footer config paths cleanly', async () => {
    const longMacPath =
      '/var/folders/9q/1234567890abcdefghijklmnopqrstuvwxyz/T/babel-live-qa-home/.babel_config.json';
    vi.spyOn(apiClient, 'getConfig').mockResolvedValueOnce({
      ...BASE_CONFIG,
      config_path: longMacPath,
      configured_preset: 'balanced',
      effective_preset: 'custom',
      policy_revision: 15,
      override_sources: {
        slim_tool_descriptions: 'env:BABEL_PROXY_SLIM_TOOL_DESCRIPTIONS',
        adaptive_budget_tokens: 'cli_flag',
        bypass_prefix_cache_guard: 'runtime_api',
      },
    });

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);

    const policyPanel = await screen.findByTestId('proxy-policy-controls');
    expect(policyPanel).toHaveTextContent('覆盖：env:BABEL_PROXY_SLIM_TOOL_DESCRIPTIONS');
    expect(policyPanel).toHaveTextContent('覆盖：cli_flag');
    expect(policyPanel).not.toHaveTextContent('覆盖：runtime_api');

    const summary = screen.getByTestId('effective-policy-summary');
    expect(summary).toHaveTextContent('存在 3 项覆盖');
    expect(summary).toHaveTextContent('bypass_prefix_cache_guard ← runtime_api');

    const configPathEl = screen.getByTestId('settings-config-path');
    expect(configPathEl).toHaveTextContent(`配置文件：${longMacPath}`);
    expect(configPathEl.className).toContain('break-all');
    expect(configPathEl.className).toContain('min-w-0');
    expect(configPathEl.parentElement?.className).toContain('flex-wrap');
    expect(configPathEl.parentElement?.className).toContain('min-w-0');
  });

  it('hydrates upstream_routes, preserves saved route keys on save, adds new routes, and tests matching via /api/routes/test', async () => {
    const configWithRoutes: ConfigResponse = {
      ...BASE_CONFIG,
      profiles: {
        ...BASE_CONFIG.profiles,
        main: {
          ...BASE_CONFIG.profiles.main,
          fallback_profile: '',
          upstream_routes: [
            {
              id: 'claude-primary',
              name: 'Claude 主备线',
              protocol: 'anthropic',
              model_pattern: 'claude-*',
              enabled: true,
              primary: {
                url: 'https://api.anthropic.com',
                api_key_configured: true,
                api_key_masked: 'sk-ant-***99',
                api_key_source: 'inline',
              },
              fallbacks: [
                {
                  url: 'https://relay.example.com',
                  model_rewrite: 'anthropic/claude-sonnet-4',
                  api_key_configured: true,
                  api_key_source: 'env',
                  api_key_env_ref: 'env:RELAY_KEY',
                },
              ],
            },
          ],
        },
      },
    };

    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(configWithRoutes);
    const saveSpy = vi.spyOn(apiClient, 'saveConfig').mockResolvedValue({ status: 'ok' });
    const testRoutesSpy = vi.spyOn(apiClient, 'testRoutes').mockResolvedValue({
      matched: true,
      route_id: 'claude-primary',
      route_name: 'Claude 主备线',
      candidates: [
        { url: 'https://api.anthropic.com', auth_mode: 'route_inline', role: 'primary' },
        {
          url: 'https://relay.example.com',
          model_rewrite: 'anthropic/claude-sonnet-4',
          auth_mode: 'route_env',
          role: 'fallback',
        },
      ],
    });

    render(
      <ToastProvider>
        <SettingsView health={MOCK_HEALTH} authRevision={0} />
      </ToastProvider>,
    );

    const routesSection = await screen.findByTestId('upstream-routes-section');
    expect(routesSection).toHaveTextContent('Claude 主备线');
    expect(routesSection).toHaveTextContent('备线 1 条');

    // Run inline route match simulation
    fireEvent.click(screen.getByRole('button', { name: '模拟路由匹配' }));
    await waitFor(() => {
      expect(testRoutesSpy).toHaveBeenCalledTimes(1);
      expect(screen.getByTestId('route-test-result')).toHaveTextContent('命中自定义路由：Claude 主备线');
    });

    // Toggle route disabled and save -> sends upstream_routes with keep_existing_api_key: true
    fireEvent.click(screen.getByLabelText('启用路由 Claude 主备线'));
    expect(screen.getByText('有未保存更改')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '保存并激活方案' }));
    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(1);
    });

    const payload = saveSpy.mock.calls[0][0];
    expect(payload.upstream_routes).toEqual([
      {
        id: 'claude-primary',
        name: 'Claude 主备线',
        protocol: 'anthropic',
        model_pattern: 'claude-*',
        enabled: false,
        primary: {
          url: 'https://api.anthropic.com',
          keep_existing_api_key: true,
        },
        fallbacks: [
          {
            url: 'https://relay.example.com',
            model_rewrite: 'anthropic/claude-sonnet-4',
            keep_existing_api_key: true,
          },
        ],
      },
    ]);
  });

  it('manages MCP tool filter & dynamic injection controls inside 03 · STRATEGY with quick-apply and full save', async () => {
    const configWithMcp: ConfigResponse = {
      ...BASE_CONFIG,
      profiles: {
        ...BASE_CONFIG.profiles,
        main: {
          ...BASE_CONFIG.profiles.main,
          fallback_profile: '',
          mcp_tool_policy: {
            blocked_servers: ['mcp__linear'],
            blocked_tools: ['mcp__github__delete_*'],
            allowed_servers: ['mcp__github'],
            dynamic_mode: 'monotonic',
            max_dynamic_tools: 32,
          },
        },
      },
    };

    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(configWithMcp);
    const updateMcpSpy = vi.spyOn(apiClient, 'updateMCPPolicy').mockResolvedValueOnce({
      ok: true,
      mcp_tool_policy: {
        blocked_servers: ['mcp__linear', 'mcp__playwright'],
        blocked_tools: ['mcp__github__delete_*'],
        allowed_servers: ['mcp__github'],
        dynamic_mode: 'monotonic',
        max_dynamic_tools: 32,
      },
    });
    const saveSpy = vi.spyOn(apiClient, 'saveConfig').mockResolvedValue({ status: 'ok' });

    render(
      <ToastProvider>
        <SettingsView health={MOCK_HEALTH} authRevision={0} />
      </ToastProvider>,
    );

    const strategySection = (await screen.findByRole('heading', { name: '压缩策略' })).closest('section');
    expect(strategySection).not.toBeNull();
    const mcpSection = screen.getByTestId('mcp-tool-filter-section');
    expect(strategySection).toContainElement(mcpSection);

    // Hydrated tags, dynamic mode, max_dynamic_tools, and preserved CLI blocked_tools
    expect(screen.getByTestId('mcp-blocked-tag-mcp__linear')).toHaveTextContent('mcp__linear');
    expect(screen.getByTestId('mcp-allowed-tag-mcp__github')).toHaveTextContent('mcp__github');
    expect(screen.getByTestId('mcp-blocked-tools-preserved')).toHaveTextContent('mcp__github__delete_*');
    expect(screen.getByTestId('mcp-dynamic-mode-monotonic')).toHaveAttribute('aria-pressed', 'true');
    expect((screen.getByLabelText('动态注入工具上限') as HTMLInputElement).value).toBe('32');

    // Add blocked server and quick-apply via POST /api/xray/mcp-policy
    const blockedInput = screen.getByLabelText('添加已屏蔽 MCP 服务');
    fireEvent.change(blockedInput, { target: { value: 'mcp__playwright' } });
    fireEvent.keyDown(blockedInput, { key: 'Enter' });
    expect(screen.getByText('有未保存更改')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '立即应用过滤' }));
    await waitFor(() => {
      expect(updateMcpSpy).toHaveBeenCalledWith({
        action: 'set_policy',
        profile: 'main',
        policy: {
          blocked_servers: ['mcp__linear', 'mcp__playwright'],
          blocked_tools: ['mcp__github__delete_*'],
          allowed_servers: ['mcp__github'],
          dynamic_mode: 'monotonic',
          max_dynamic_tools: 32,
        },
      });
      expect(screen.getByTestId('mcp-policy-status')).toHaveTextContent('已更新并立即生效');
    });

    // Switch to per_turn + max_dynamic_tools=16 and persist via full saveConfig
    fireEvent.click(screen.getByRole('button', { name: '每轮精确裁剪（无缓存中转站）' }));
    fireEvent.change(screen.getByLabelText('动态注入工具上限'), { target: { value: '16' } });
    fireEvent.click(screen.getByRole('button', { name: '保存并激活方案' }));

    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(1);
    });

    expect(saveSpy.mock.calls[0][0].mcp_tool_policy).toEqual({
      blocked_servers: ['mcp__linear', 'mcp__playwright'],
      blocked_tools: ['mcp__github__delete_*'],
      allowed_servers: ['mcp__github'],
      dynamic_mode: 'per_turn',
      max_dynamic_tools: 16,
    });
  });

  it('integrates top-level GuardrailsAndTierSection and persists cross-protocol target_protocol on upstream routes', async () => {
    const configWithCrossProto: ConfigResponse = {
      ...BASE_CONFIG,
      profiles: {
        ...BASE_CONFIG.profiles,
        main: {
          ...BASE_CONFIG.profiles.main,
          fallback_profile: '',
          upstream_routes: [
            {
              id: 'claude-to-openai',
              name: 'Claude 转 OpenAI',
              protocol: 'anthropic',
              model_pattern: 'claude-*',
              enabled: true,
              primary: {
                url: 'https://api.openai.com/v1',
                target_protocol: 'openai',
                model_rewrite: 'gpt-4.1',
              },
            },
          ],
        },
      },
    };

    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(configWithCrossProto);
    vi.spyOn(apiClient, 'getGuardrails').mockResolvedValue({
      guardrails: {
        loop_detection_enabled: true,
        loop_threshold: 4,
        loop_window_seconds: 180,
        loop_hard_stop: false,
        hourly_budget_usd: 1,
        daily_budget_usd: 10,
        budget_hard_stop: false,
      },
      tier_routing: {
        enabled: false,
        fast_model: '',
        fast_upstream_url: '',
        max_prompt_tokens: 1200,
        skip_if_tools_used: true,
      },
      hourly_spend_usd: 0.125,
      daily_spend_usd: 1.5,
      alerts_total: 0,
      recent_alerts: [],
    });
    const updateGuardSpy = vi.spyOn(apiClient, 'updateGuardrails').mockResolvedValue({
      guardrails: {
        loop_detection_enabled: true,
        loop_threshold: 4,
        loop_window_seconds: 180,
        loop_hard_stop: true,
        hourly_budget_usd: 1,
        daily_budget_usd: 10,
        budget_hard_stop: false,
      },
      tier_routing: {
        enabled: false,
        fast_model: '',
        fast_upstream_url: '',
        max_prompt_tokens: 1200,
        skip_if_tools_used: true,
      },
      hourly_spend_usd: 0.125,
      daily_spend_usd: 1.5,
      alerts_total: 0,
      recent_alerts: [],
    });

    render(
      <ToastProvider>
        <SettingsView health={MOCK_HEALTH} authRevision={0} />
      </ToastProvider>,
    );

    const routesSection = await screen.findByTestId('upstream-routes-section');
    expect(routesSection).toHaveTextContent('跨协议 → OpenAI');

    const guardSection = await screen.findByTestId('guardrails-and-tier-section');
    expect(guardSection.tagName).toBe('SECTION');
    expect(guardSection.className).toContain('babel-hairline-panel');
    await waitFor(() => {
      expect(screen.getByTestId('guardrails-hourly-spend')).toHaveTextContent('$0.125');
      expect(screen.getByTestId('guardrails-daily-spend')).toHaveTextContent('$1.50');
    });

    fireEvent.click(screen.getByLabelText('死循环硬熔断'));
    fireEvent.click(screen.getByRole('button', { name: '保存并立即生效' }));

    await waitFor(() => {
      expect(updateGuardSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          guardrails: expect.objectContaining({
            loop_detection_enabled: true,
            loop_threshold: 4,
            loop_window_seconds: 180,
            loop_hard_stop: true,
          }),
          tier_routing: expect.objectContaining({
            enabled: false,
          }),
        }),
      );
    });
  });

  it('renders read-only ProjectRulesSection in SettingsPage with declared rules and status badges', async () => {
    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(BASE_CONFIG);
    vi.spyOn(apiClient, 'getRules').mockResolvedValue({
      workspace_dir: '/workspace/babel-app',
      rules_file: '.babelrules.json',
      rules_loaded: true,
      ignore_file: '.babelignore',
      ignore_loaded: true,
      preserve_paths: ['docs/legal/**'],
      ignore_patterns: ['*.lock'],
      rules: [
        {
          name: 'preserve-specs',
          match_path: 'specs/**',
          action: 'preserve',
        },
        {
          name: 'aggressive-shell',
          match_tool: 'bash*',
          action: 'aggressive',
        },
      ],
    });

    render(
      <ToastProvider>
        <SettingsView health={MOCK_HEALTH} authRevision={0} />
      </ToastProvider>,
    );

    const rulesSection = await screen.findByTestId('project-rules-section');
    expect(rulesSection.tagName).toBe('SECTION');
    expect(rulesSection.className).toContain('babel-hairline-panel');
    await waitFor(() => {
      expect(rulesSection).toHaveTextContent('/workspace/babel-app');
      expect(rulesSection).toHaveTextContent('preserve-specs');
      expect(rulesSection).toHaveTextContent('原文保留');
      expect(rulesSection).toHaveTextContent('aggressive-shell');
      expect(rulesSection).toHaveTextContent('激进折叠');
    });
  });
});
