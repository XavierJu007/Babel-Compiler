import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, clearBabelAuthToken } from '../api/client';
import type { ConfigResponse, HealthResponse } from '../api/types';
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

  it('prevents self-loop fallback_profile and warns on missing or unkeyed linked profiles', async () => {
    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(BASE_CONFIG);

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);

    await waitFor(() => {
      expect(screen.getByText(/检测到已保存配置存在自循环 fallback_profile/)).toBeInTheDocument();
    });

    // Self ('main') must be excluded from fallback_profile options
    const fallbackSelect = screen.getByLabelText('备用溢出方案') as HTMLSelectElement;
    const optionValues = Array.from(fallbackSelect.options).map((o) => o.value);
    expect(optionValues).not.toContain('main');
    expect(optionValues).toContain('healthy-backup');
    expect(fallbackSelect.value).toBe('');

    // Missing linked profile ('deleted-auditor') -> 当前不可用 warning
    expect(screen.getByText(/独立审计方案 \[deleted-auditor\] 当前不可用/)).toBeInTheDocument();

    // Unkeyed linked profile ('unkeyed-reader') -> missing API Key warning
    expect(screen.getByText(/盲读阅读器方案 \[unkeyed-reader\] 尚未配置 API Key/)).toBeInTheDocument();
  });

  it('resets stale placeholder, API key, reasoning_effort, and linked fields when applying a preset', async () => {
    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(BASE_CONFIG);

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);

    await waitFor(() => {
      expect(screen.getByLabelText('API Key')).toHaveAttribute(
        'placeholder',
        expect.stringContaining('sk-***1234'),
      );
    });

    // Enter a secret first, then click DeepSeek preset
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
    const deleteBtn = screen.getByRole('button', { name: '删除方案' });
    fireEvent.click(saveBtn);

    expect(saveBtn).toBeDisabled();
    expect(headerSaveBtn).toBeDisabled();
    expect(deleteBtn).toBeDisabled();

    resolveSave();

    await waitFor(() => {
      expect(saveSpy).toHaveBeenCalledTimes(1);
      expect(getSpy).toHaveBeenCalledTimes(2);
      expect(screen.getByText(/回读验证失败：回读网络超时/)).toBeInTheDocument();
    });

    // Dirty flag must remain set when post-save verification failed
    expect(screen.getByText('有未保存更改')).toBeInTheDocument();
  });

  it('tests connectivity, switches themes, and manages sessionStorage auth token', async () => {
    vi.spyOn(apiClient, 'getConfig').mockResolvedValue(BASE_CONFIG);
    vi.spyOn(apiClient, 'testConfig').mockResolvedValue({
      ok: true,
      detail: '200 OK',
      latency_ms: 85,
      status_code: 200,
      target_url: 'https://api.openai.com/v1/chat/completions',
      model: 'gpt-4o-mini',
    });

    render(<SettingsView health={MOCK_HEALTH} authRevision={0} />);
    await waitFor(() => {
      expect(screen.getByRole('button', { name: '测试连通性' })).toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: '测试连通性' }));
    await waitFor(() => {
      expect(screen.getByText(/连接正常：200 OK/)).toBeInTheDocument();
      expect(screen.getByText(/85 ms/)).toBeInTheDocument();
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
});
