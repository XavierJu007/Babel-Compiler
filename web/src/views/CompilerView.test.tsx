import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, BabelApiError } from '../api/client';
import type { CompileResp, DomainsResponse, HealthResponse, PromptAnalysis } from '../api/types';
import { ToastProvider } from '../components/ui/ToastProvider';
import CompilerView from './CompilerView';

const MOCK_HEALTH: HealthResponse = {
  status: 'ok',
  version: 'v1.0.0',
  circuit: { state: 'CLOSED' },
  concurrency: { limit: 4, in_flight: 0 },
  adaptive_concurrency: {},
  proxy_speed: {
    dry_run: false,
    validation_cache_ttl: '1h',
    negative_cache_ttl: '1m',
    compile_budget: '5s',
    async_warmup: true,
    skip_cache_control: true,
    validation_cache_persist: true,
    compress_developer: true,
    compress_tool_results: true,
    auto_repair_literals: true,
    compress_tool_descriptions: false,
    tool_result_distill: 'off',
    warmup_user_min_hits: 2,
    min_runes: 150,
    skip_non_prose: true,
    local_fast_path: true,
    warmup_workers: 2,
    default_domains: ['auto'],
    tool_result_keep_recent: 2,
  },
  metrics: {} as HealthResponse['metrics'],
  roi: {} as HealthResponse['roi'],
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
    upstream_gemini: 'https://generativelanguage.googleapis.com',
    compiler_input_usd_per_1m: 0.14,
    compiler_output_usd_per_1m: 0.28,
    consumer_input_usd_per_1m: 3,
    cache_read_discount: 0.9,
  },
  cache: { entries: 0, bytes: 0 },
};

const MOCK_DOMAINS: DomainsResponse = {
  status: 'ok',
  count: 2,
  domains: [
    { schema_version: 1, name: 'common', label: '公共逻辑', version: 1, source: 'builtin', entries: [] },
    { schema_version: 1, name: 'coding-agent', label: '编程代理', version: 1, source: 'builtin', entries: [] },
  ],
  public_symbols: [],
  global_dir: '/tmp/global',
  workspace_dir: '/tmp/workspace',
  warning: '示例警告：custom-bad.json 格式异常已跳过',
};

const MOCK_ANALYSIS: PromptAnalysis = {
  original_tokens: 120,
  original_chars: 300,
  lines: 5,
  measurement_kind: 'exact',
  measurement_encoding: 'o200k_base',
  language: 'zh',
  protected_tokens: 12,
  json_tokens: 0,
  code_tokens: 0,
  technical_tokens: 10,
  prose_tokens: 98,
  protected_ratio: 0.1,
  json_ratio: 0,
  local_fast_tokens: 100,
  local_fast_saved_tokens: 20,
  local_fast_saved_pct: 16.7,
  local_fast_changed: true,
  recommended_strategy: 'llm_compile',
  reasons: ['包含较多自然语言约束，建议语义编译。'],
  estimated_break_even_turns: 2,
};

function makeCompileResp(compiled: string): CompileResp {
  return {
    compiled,
    dialect: 'babel',
    cache_hit: false,
    strategy: 'llm_compile',
    elapsed_ms: 420,
    validation: {
      status: 'passed',
      method: 'llm_compare',
      policy_version: 'semantic-gate-v2',
      issues: [],
      stages: [
        {
          name: 'local_checks',
          status: 'passed',
          policy_version: 'semantic-gate-v2',
          issues: [],
          duration_ms: 1,
        },
      ],
    },
    stats: {
      original_chars: 200,
      compiled_chars: compiled.length,
      original_tokens: 100,
      compiled_tokens: 45,
      compression_ratio: '55.0%',
      measurement_kind: 'exact',
      measurement_source: 'tiktoken-go/tokenizer',
      measurement_scope: 'text',
      measurement_encoding: 'o200k_base',
      measurement_version: '1.0',
    },
  };
}

describe('CompilerView', () => {
  beforeEach(() => {
    localStorage.clear();
    vi.restoreAllMocks();
    vi.spyOn(apiClient, 'getDomains').mockResolvedValue(MOCK_DOMAINS);
    vi.spyOn(apiClient, 'analyze').mockResolvedValue(MOCK_ANALYSIS);
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('handles SSE delta reset cleanly without concatenating stale pass-1 text and opens DiffViewer', async () => {
    vi.spyOn(apiClient, 'compileStream').mockImplementation(async (_req, callbacks) => {
      callbacks?.onStage?.('generating', { stage: 'generating' });
      callbacks?.onDelta?.('```babel\nstale pass-1 draft\n```', false);
      callbacks?.onDelta?.('clean unwrapped graph', true);
      return makeCompileResp('clean unwrapped graph');
    });

    render(<CompilerView health={MOCK_HEALTH} authRevision={0} />);

    await waitFor(() => {
      expect(screen.getByText(/custom-bad\.json/)).toBeInTheDocument();
    });

    const input = screen.getByLabelText('原文 Prompt');
    const sample = '请严格执行全部校验约束并保留所有编号条目。';
    fireEvent.change(input, { target: { value: sample } });
    expect(screen.getByTestId('codepoint-counter')).toHaveTextContent(`${Array.from(sample).length} 字`);

    fireEvent.click(screen.getByRole('button', { name: '编译' }));

    await waitFor(() => {
      const output = screen.getByLabelText('Babel 语义图输出') as HTMLTextAreaElement;
      expect(output.value).toBe('clean unwrapped graph');
    });

    fireEvent.click(screen.getByRole('button', { name: /Diff 对比/ }));
    expect(screen.getByText(/对比视图/)).toBeInTheDocument();
  });

  it('aborts active compile and resets controls when editing input mid-flight', async () => {
    let capturedSignal: AbortSignal | undefined;
    vi.spyOn(apiClient, 'compileStream').mockImplementation(
      (_req, callbacks, signal) =>
        new Promise((_resolve, reject) => {
          capturedSignal = signal;
          callbacks?.onStage?.('generating', { stage: 'generating' });
          callbacks?.onDelta?.('partial stream chunk', false);
          signal?.addEventListener('abort', () => {
            reject(new DOMException('Aborted', 'AbortError'));
          });
        }),
    );

    render(<CompilerView health={MOCK_HEALTH} authRevision={0} />);

    const input = screen.getByLabelText('原文 Prompt');
    fireEvent.change(input, { target: { value: 'Initial prompt for active compilation' } });
    fireEvent.click(screen.getByRole('button', { name: '编译' }));

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /停止/ })).toBeInTheDocument();
    });
    expect(capturedSignal?.aborted).toBe(false);

    // Mid-flight input edit must abort active compile and reset buttons/progress.
    fireEvent.change(input, { target: { value: 'Edited prompt mid-flight' } });

    await waitFor(() => {
      expect(capturedSignal?.aborted).toBe(true);
      expect(screen.queryByRole('button', { name: /停止/ })).not.toBeInTheDocument();
      expect(screen.getByRole('button', { name: '编译' })).not.toBeDisabled();
    });
  });

  it('clears stale partial draft when clicking 停止 during streaming compile', async () => {
    vi.spyOn(apiClient, 'compileStream').mockImplementation(
      (_req, callbacks, signal) =>
        new Promise((_resolve, reject) => {
          callbacks?.onStage?.('compiling', { stage: 'compiling' });
          callbacks?.onDelta?.('stale partial output chunk', false);
          signal?.addEventListener('abort', () => {
            reject(new DOMException('Aborted', 'AbortError'));
          });
        }),
    );

    render(<CompilerView health={MOCK_HEALTH} authRevision={0} />);

    const input = screen.getByLabelText('原文 Prompt');
    fireEvent.change(input, { target: { value: 'Prompt to cancel midway' } });
    fireEvent.click(screen.getByRole('button', { name: '编译' }));

    await waitFor(() => {
      const out = screen.getByLabelText('Babel 语义图输出') as HTMLTextAreaElement;
      expect(out.value).toContain('stale partial output chunk');
    });

    fireEvent.click(screen.getByRole('button', { name: /停止/ }));

    await waitFor(() => {
      const out = screen.getByLabelText('Babel 语义图输出') as HTMLTextAreaElement;
      expect(out.value).toBe('');
      expect(screen.queryByRole('button', { name: /停止/ })).not.toBeInTheDocument();
    });
  });

  it('dispatches babel:open-settings event when missing API key fails with SSE 502 or HTTP 400', async () => {
    const settingsSpy = vi.fn();
    window.addEventListener('babel:open-settings', settingsSpy);

    vi.spyOn(apiClient, 'compileStream')
      .mockRejectedValueOnce(new BabelApiError('当前配置方案 [main] 未设置 API Key', { status: 502 }))
      .mockRejectedValueOnce(new BabelApiError('当前配置方案 [main] 未设置 API Key', { status: 400 }));

    render(<CompilerView health={MOCK_HEALTH} authRevision={0} />);

    const input = screen.getByLabelText('原文 Prompt');
    fireEvent.change(input, { target: { value: 'Prompt triggering missing key error' } });

    fireEvent.click(screen.getByRole('button', { name: '编译' }));
    await waitFor(() => {
      expect(settingsSpy).toHaveBeenCalledTimes(1);
    });

    // Also verify Ctrl+Enter shortcut triggers compile & 400 opens settings too.
    fireEvent.keyDown(input, { key: 'Enter', ctrlKey: true });
    await waitFor(() => {
      expect(settingsSpy).toHaveBeenCalledTimes(2);
    });

    window.removeEventListener('babel:open-settings', settingsSpy);
  });

  it('guards /api/analyze against stale out-of-order responses using analyzeSeq', async () => {
    vi.useFakeTimers();
    let resolveFirst!: (val: PromptAnalysis) => void;
    let resolveSecond!: (val: PromptAnalysis) => void;

    const firstPromise = new Promise<PromptAnalysis>((res) => {
      resolveFirst = res;
    });
    const secondPromise = new Promise<PromptAnalysis>((res) => {
      resolveSecond = res;
    });

    const analyzeSpy = vi
      .spyOn(apiClient, 'analyze')
      .mockReturnValueOnce(firstPromise)
      .mockReturnValueOnce(secondPromise);

    render(<CompilerView health={MOCK_HEALTH} authRevision={0} />);
    const input = screen.getByLabelText('原文 Prompt');

    fireEvent.change(input, { target: { value: 'First input text' } });
    await act(async () => {
      vi.advanceTimersByTime(300);
    });
    expect(analyzeSpy).toHaveBeenCalledTimes(1);

    fireEvent.change(input, { target: { value: 'Second newer input text' } });
    await act(async () => {
      vi.advanceTimersByTime(300);
    });
    expect(analyzeSpy).toHaveBeenCalledTimes(2);

    await act(async () => {
      resolveSecond({
        ...MOCK_ANALYSIS,
        original_tokens: 777,
        reasons: ['NEW_ANALYSIS_REASON'],
      });
      await Promise.resolve();
    });

    expect(screen.getByTestId('codepoint-counter')).toHaveTextContent('777 tok');
    expect(screen.getByTestId('codepoint-counter')).not.toHaveTextContent('~');
    expect(screen.getAllByText(/777 tok/).length).toBeGreaterThanOrEqual(2);
    expect(screen.getByText('NEW_ANALYSIS_REASON')).toBeInTheDocument();

    // Resolve stale first response later — must NOT overwrite newer analysis!
    await act(async () => {
      resolveFirst({
        ...MOCK_ANALYSIS,
        original_tokens: 111,
        reasons: ['STALE_ANALYSIS_REASON'],
      });
      await Promise.resolve();
    });

    expect(screen.getByTestId('codepoint-counter')).toHaveTextContent('777 tok');
    expect(screen.getAllByText(/777 tok/).length).toBeGreaterThanOrEqual(2);
    expect(screen.queryByText(/111 tok/)).not.toBeInTheDocument();
    expect(screen.queryByText('STALE_ANALYSIS_REASON')).not.toBeInTheDocument();
  });

  it('shows copy-to-clipboard toast via ToastProvider and toggles DiffViewer side-by-side / unified modes', async () => {
    vi.spyOn(apiClient, 'compileStream').mockResolvedValue(makeCompileResp('compiled short graph'));
    const writeTextSpy = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: writeTextSpy },
    });

    render(
      <ToastProvider>
        <CompilerView health={MOCK_HEALTH} authRevision={0} />
      </ToastProvider>,
    );

    const input = screen.getByLabelText('原文 Prompt');
    fireEvent.change(input, { target: { value: 'Original line one\nOriginal line two' } });
    fireEvent.click(screen.getByRole('button', { name: '编译' }));

    await waitFor(() => {
      expect((screen.getByLabelText('Babel 语义图输出') as HTMLTextAreaElement).value).toBe('compiled short graph');
    });

    // Token delta & validation breakdown visible
    expect(screen.getByText('-55 tok')).toBeInTheDocument();
    expect(screen.getByText(/420 ms/)).toBeInTheDocument();
    expect(screen.getByText('语义门禁校验')).toBeInTheDocument();

    // Copy triggers toast
    fireEvent.click(screen.getByRole('button', { name: '复制' }));
    await waitFor(() => {
      expect(writeTextSpy).toHaveBeenCalledWith('compiled short graph');
      expect(screen.getByText('已复制编译结果')).toBeInTheDocument();
    });

    // DiffViewer toggles side-by-side / unified
    fireEvent.click(screen.getByRole('button', { name: /Diff 对比/ }));
    expect(screen.getByText(/对比视图 · 并排对照/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '统一' }));
    expect(screen.getByText(/对比视图 · 统一差异/)).toBeInTheDocument();
  });

  it('displays partial chunk adoption telemetry and switches to 真实 A/B 保真对比 preserving shared prompt draft', async () => {
    vi.spyOn(apiClient, 'compileStream').mockResolvedValue({
      ...makeCompileResp('partial chunk output'),
      strategy: 'llm_parallel',
      adopted_chunks: 3,
      fallback_chunks: 1,
      total_chunks: 4,
    });
    const abSpy = vi.spyOn(apiClient, 'compileABEval').mockResolvedValue({
      original: 'Long coding agent instructions',
      compiled: 'Compact coding agent instructions',
      orig_tokens: 180,
      comp_tokens: 92,
      saved_tokens: 88,
      saved_pct: 48.9,
      compile_ms: 145,
      adopted_chunks: 2,
      fallback_chunks: 0,
      total_chunks: 2,
      validation: { status: 'passed', method: 'llm_compare' },
      upstream_ran: false,
    });

    render(
      <ToastProvider>
        <CompilerView health={MOCK_HEALTH} authRevision={0} />
      </ToastProvider>,
    );

    const input = screen.getByLabelText('原文 Prompt');
    fireEvent.change(input, { target: { value: 'Long coding agent instructions' } });
    fireEvent.click(screen.getByRole('button', { name: '编译' }));

    await waitFor(() => {
      expect(screen.getByTestId('chunk-adoption-tag')).toHaveTextContent('分块采纳 3/4（回退 1）');
      expect(screen.getByTestId('chunk-adoption-summary')).toHaveTextContent('分段并行采纳：3/4 块');
    });

    // Switch workbench mode to 真实 A/B 保真对比 -> shared prompt draft carries over
    fireEvent.click(screen.getByRole('button', { name: '真实 A/B 保真对比' }));
    expect(screen.getByTestId('ab-compare-panel')).toBeInTheDocument();
    expect(
      (screen.getByLabelText('真实 A/B 保真对比（原文 vs 巴别语压缩）') as HTMLTextAreaElement).value,
    ).toBe('Long coding agent instructions');

    fireEvent.click(screen.getByRole('button', { name: '开始 A/B 保真对比' }));
    await waitFor(() => {
      expect(abSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          text: 'Long coding agent instructions',
          profile: 'main',
          run_upstream: false,
        }),
        expect.any(AbortSignal),
      );
      expect(screen.getByTestId('ab-chunk-adoption')).toHaveTextContent('分块采纳 2/2（全部通过）');
    });
  });
});
