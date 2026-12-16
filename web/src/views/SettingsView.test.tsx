import { fireEvent, render, screen, waitFor } from '@testing-library/react';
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
  });

  it('organizes 7 progressive-disclosure sections with 3 strategy presets and advanced collapsed by default', async () => {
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

    // Strategy presets use native radio inputs and Data Handling Summary is rendered
    expect(screen.getByRole('radio', { name: /仅本地压缩/ })).toBeInTheDocument();
    expect(screen.getByRole('radio', { name: /极速模式/ })).toBeInTheDocument();
    expect(screen.getByRole('radio', { name: /平衡模式（推荐）/ })).toBeChecked();
    expect(screen.getByRole('radio', { name: /自定义模式/ })).toBeInTheDocument();

    const dataSummary = screen.getByTestId('data-handling-summary');
    expect(dataSummary).toHaveTextContent('当前配置的数据处理摘要');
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

    // 1) Switch dirty profile -> ConfirmDialog -> cancel keeps dirty draft
    fireEvent.change(screen.getByLabelText('选择已有方案'), { target: { value: 'healthy-backup' } });
    expect(screen.getByText('放弃修改并切换到方案 [healthy-backup]？')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '保留编辑' }));
    expect((screen.getByLabelText('编译模型名称') as HTMLInputElement).value).toBe('dirty-model');

    // 2) Create new dirty profile -> ConfirmDialog -> confirm creates draft & toast
    fireEvent.click(screen.getByRole('button', { name: '新建方案' }));
    expect(screen.getByText('放弃修改并新建方案？')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '放弃并继续' }));
    await waitFor(() => {
      expect(screen.getByText(/已创建新方案草稿/)).toBeInTheDocument();
    });

    fireEvent.change(screen.getByLabelText('选择已有方案'), { target: { value: 'healthy-backup' } });
    fireEvent.click(screen.getByRole('button', { name: '放弃并继续' }));
    await waitFor(() => {
      expect(screen.getByText('已切换到方案 [healthy-backup]')).toBeInTheDocument();
    });

    // 3) Delete profile -> ConfirmDialog
    fireEvent.click(screen.getByRole('button', { name: '删除方案' }));
    expect(screen.getByText('删除配置方案 [healthy-backup]？')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '确认删除' }));
    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledWith({ action: 'delete', profile_name: 'healthy-backup' });
      expect(screen.getByText('已删除方案 [healthy-backup]')).toBeInTheDocument();
    });

    // 4) Clear cache -> ConfirmDialog
    fireEvent.click(screen.getByRole('button', { name: '清空缓存' }));
    expect(screen.getByText('清空本地编译与校验缓存？')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '确认清空' }));
    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledWith({ action: 'clear_cache' });
      expect(screen.getByText('已清空本地缓存')).toBeInTheDocument();
    });

    // 5) Shutdown service -> ConfirmDialog
    fireEvent.click(screen.getByRole('button', { name: '关闭服务' }));
    expect(screen.getByText('停止本机 Babel 服务与透明代理？')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '确认停止服务' }));
    await waitFor(() => {
      expect(shutdownSpy).toHaveBeenCalledTimes(1);
      expect(screen.getByText('已发送停止服务指令')).toBeInTheDocument();
    });

    expect(windowConfirmSpy).not.toHaveBeenCalled();
  });
});
