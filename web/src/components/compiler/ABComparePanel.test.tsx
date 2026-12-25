import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient, BabelApiError } from '../../api/client';
import type { ABEvalResponse, HealthResponse } from '../../api/types';
import { ToastProvider } from '../ui/ToastProvider';
import ABComparePanel, { formatOverlapScorePct } from './ABComparePanel';

const MOCK_HEALTH = {
  status: 'ok',
  version: 'v2.7.0',
  circuit: { state: 'CLOSED' },
  concurrency: { limit: 4, in_flight: 0 },
  adaptive_concurrency: {},
  proxy_speed: {} as HealthResponse['proxy_speed'],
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
    consumer_input_usd_per_1m: 3.0,
    cache_read_discount: 0.9,
  },
  cache: { entries: 0, bytes: 0 },
} as HealthResponse;

const LIVE_AB_RESPONSE: ABEvalResponse = {
  original: 'You MUST NEVER log secrets.\nAlways verify --config before saving.',
  compiled: 'NEVER log secrets. Verify --config pre-save.',
  orig_tokens: 240,
  comp_tokens: 108,
  saved_tokens: 132,
  saved_pct: 55.0,
  compile_ms: 186,
  adopted_chunks: 3,
  fallback_chunks: 1,
  total_chunks: 4,
  validation: {
    status: 'passed',
    method: 'llm_compare',
    summary: '全部硬约束与 CLI 参数完整保留',
    issues: [],
  },
  upstream_ran: true,
  orig_reply: '1. NEVER log secrets.\n2. Always verify --config before saving.',
  comp_reply: '1. NEVER log secrets.\n2. Verify --config before saving.',
  orig_latency_ms: 910,
  comp_latency_ms: 740,
  orig_prompt_tokens: 268,
  comp_prompt_tokens: 134,
  overlap_score: 0.942,
  net_usd_delta: 0.00038,
};

describe('ABComparePanel', () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    vi.restoreAllMocks();
  });

  it('formats overlap_score consistently for both 0..1 and 0..100 scales', () => {
    expect(formatOverlapScorePct(0.942)).toBe('94.2%');
    expect(formatOverlapScorePct(1)).toBe('100.0%');
    expect(formatOverlapScorePct(0)).toBe('0.0%');
    expect(formatOverlapScorePct(87.5)).toBe('87.5%');
    expect(formatOverlapScorePct(undefined)).toBe('—');
  });

  it('keeps upstream_api_key strictly in memory (type=password, never stored) and renders full A/B fidelity comparison', async () => {
    const abSpy = vi.spyOn(apiClient, 'compileABEval').mockResolvedValueOnce(LIVE_AB_RESPONSE);

    render(
      <ToastProvider>
        <ABComparePanel
          health={MOCK_HEALTH}
          profileName="main"
          initialText={'You MUST NEVER log secrets.\nAlways verify --config before saving.'}
        />
      </ToastProvider>,
    );

    // Enable live upstream mode
    fireEvent.click(screen.getByLabelText('运行真实上游模型 A/B 回复对比'));

    const keyInput = screen.getByLabelText('上游 API Key') as HTMLInputElement;
    expect(keyInput.type).toBe('password');
    expect(screen.getByTestId('ab-upstream-key-hint')).toHaveTextContent(
      '仅本次请求内存透传，绝不保存，也不会借用编译模型 Key',
    );

    // Fill ephemeral key, model, and protocol
    fireEvent.change(screen.getByLabelText('A/B 编译领域'), { target: { value: 'code' } });
    fireEvent.change(screen.getByLabelText('A/B 上游协议'), { target: { value: 'openai' } });
    fireEvent.change(screen.getByLabelText('A/B 上游模型'), { target: { value: 'gpt-4o-mini' } });
    fireEvent.change(keyInput, { target: { value: 'sk-ephemeral-ab-test-999' } });

    // Eye toggle switches password <-> text cleanly
    fireEvent.click(screen.getByRole('button', { name: '显示上游 API Key' }));
    expect(keyInput.type).toBe('text');
    fireEvent.click(screen.getByRole('button', { name: '隐藏上游 API Key' }));
    expect(keyInput.type).toBe('password');

    // Run evaluation
    fireEvent.click(screen.getByRole('button', { name: '开始 A/B 保真对比' }));

    await waitFor(() => {
      expect(abSpy).toHaveBeenCalledWith(
        expect.objectContaining({
          text: 'You MUST NEVER log secrets.\nAlways verify --config before saving.',
          domain: 'code',
          profile: 'main',
          run_upstream: true,
          upstream_protocol: 'openai',
          upstream_model: 'gpt-4o-mini',
          upstream_api_key: 'sk-ephemeral-ab-test-999',
        }),
        expect.any(AbortSignal),
      );
    });

    // Browser storages must remain completely untouched by upstream_api_key
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);

    // Metrics, partial chunk adoption, overlap score, and side-by-side Arm A / Arm B replies render cleanly
    expect(screen.getByTestId('ab-eval-results')).toHaveTextContent('240 → 108 tok');
    expect(screen.getByTestId('ab-eval-results')).toHaveTextContent('省 132 tok (55.0%)');
    expect(screen.getByTestId('ab-chunk-adoption')).toHaveTextContent('分块采纳 3/4（1 块回退）');
    expect(screen.getByTestId('ab-overlap-score')).toHaveTextContent('重合度 94.2%');
    expect(screen.getByTestId('ab-net-usd-delta')).toHaveTextContent('+$0.00038');
    expect(screen.getByTestId('ab-arm-a-reply')).toHaveTextContent('Always verify --config before saving.');
    expect(screen.getByTestId('ab-arm-b-reply')).toHaveTextContent('Verify --config before saving.');

    // Toggle both Prompt Diff and Reply Diff views cleanly
    fireEvent.click(screen.getByRole('button', { name: 'Diff 差异' }));
    fireEvent.click(screen.getByRole('button', { name: '回复差异 Diff' }));
    expect(screen.getAllByText(/对比视图/).length).toBe(2);
  });

  it('preserves compile results on upstream_error, surfaces missing API key CTA, and supports aborting in-flight eval', async () => {
    const onOpenSettings = vi.fn();

    // 1) Partial result with upstream_error keeps compiled prompt visible
    vi.spyOn(apiClient, 'compileABEval').mockResolvedValueOnce({
      ...LIVE_AB_RESPONSE,
      upstream_ran: false,
      upstream_error: '上游返回 HTTP 401：无效的上游 API Key',
      orig_reply: undefined,
      comp_reply: undefined,
      overlap_score: undefined,
      net_usd_delta: undefined,
    });

    render(
      <ToastProvider>
        <ABComparePanel
          health={MOCK_HEALTH}
          profileName="main"
          initialText="Preserve every constraint strictly."
          onOpenSettings={onOpenSettings}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByRole('button', { name: '开始 A/B 保真对比' }));
    await waitFor(() => {
      expect(screen.getByTestId('ab-upstream-error')).toHaveTextContent('上游返回 HTTP 401');
    });
    expect(screen.getByTestId('ab-eval-results')).toHaveTextContent('NEVER log secrets.');

    // 2) Missing compiler API key error exposes actionable Settings CTA
    vi.spyOn(apiClient, 'compileABEval').mockRejectedValueOnce(
      new BabelApiError('当前配置方案 [main] 未设置 API Key', { status: 400 }),
    );
    fireEvent.click(screen.getByRole('button', { name: '开始 A/B 保真对比' }));
    await waitFor(() => {
      expect(screen.getByTestId('ab-eval-error')).toHaveTextContent('未配置编译模型 API Key');
    });
    fireEvent.click(screen.getByRole('button', { name: '前往配置 API Key' }));
    expect(onOpenSettings).toHaveBeenCalledTimes(1);

    // 3) In-flight eval can be stopped cleanly via AbortSignal
    let capturedSignal: AbortSignal | undefined;
    vi.spyOn(apiClient, 'compileABEval').mockImplementationOnce(
      (_req, signal) =>
        new Promise((_resolve, reject) => {
          capturedSignal = signal;
          signal?.addEventListener('abort', () => {
            reject(new DOMException('Aborted', 'AbortError'));
          });
        }),
    );

    fireEvent.click(screen.getByRole('button', { name: '开始 A/B 保真对比' }));
    const stopBtn = await screen.findByRole('button', { name: '停止评测' });
    expect(capturedSignal?.aborted).toBe(false);
    fireEvent.click(stopBtn);
    await waitFor(() => {
      expect(capturedSignal?.aborted).toBe(true);
      expect(screen.queryByRole('button', { name: '停止评测' })).not.toBeInTheDocument();
    });
  });

  it('renders neutral rejected KPI and warning toast when validation.status === "failed"', async () => {
    const failedCompileOnly: ABEvalResponse = {
      original: 'You MUST NEVER log secrets.\nAlways verify --config before saving.',
      compiled: 'short dropped candidate',
      orig_tokens: 190,
      comp_tokens: 15,
      saved_tokens: 175,
      saved_pct: 92.1,
      compile_ms: 140,
      validation: {
        status: 'failed',
        method: 'literal_guard',
        summary: '丢失硬约束 --config',
        issues: ['missing literal: --config'],
      },
      upstream_ran: false,
    };

    const failedWithUpstream: ABEvalResponse = {
      ...failedCompileOnly,
      upstream_ran: true,
      orig_reply: 'Always verify --config.',
      comp_reply: 'No constraint found.',
      orig_latency_ms: 600,
      comp_latency_ms: 520,
      overlap_score: 0.32,
      net_usd_delta: 0.00042,
    };

    vi.spyOn(apiClient, 'compileABEval')
      .mockResolvedValueOnce(failedCompileOnly)
      .mockResolvedValueOnce(failedWithUpstream);

    render(
      <ToastProvider>
        <ABComparePanel
          health={MOCK_HEALTH}
          profileName="main"
          initialText={'You MUST NEVER log secrets.\nAlways verify --config before saving.'}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByRole('button', { name: '开始 A/B 保真对比' }));

    const results = await screen.findByTestId('ab-eval-results');
    expect(results).toHaveTextContent('原文 / 候选 Token');
    expect(results).toHaveTextContent('190 / 候选 15 tok');
    expect(results).toHaveTextContent('校验未通过');
    expect(results).toHaveTextContent('missing literal: --config');
    expect(results).toHaveTextContent('Arm B · 未采纳候选（15 tok）');
    expect(results).not.toHaveTextContent('省 175 tok');

    const savingsCell = screen.getByTestId('ab-token-savings');
    expect(savingsCell).toHaveTextContent('0 tok（候选未通过门禁，未采纳）');
    expect(savingsCell.className).toContain('text-[var(--text-muted)]');
    expect(savingsCell.className).not.toContain('text-[var(--status-ok)]');

    const toastHeading = screen.getByText('编译候选未通过校验门禁，请查看右侧问题明细');
    const toastCard = toastHeading.closest('[role="status"]');
    expect(toastCard).not.toBeNull();
    expect(toastCard?.className).toContain('border-[var(--status-warn)]');
    expect(screen.queryByText('A/B 编译评测完成')).not.toBeInTheDocument();

    // Even when live upstream ran, failed gate keeps neutral KPI/net-delta and warning toast
    fireEvent.click(screen.getByRole('button', { name: '开始 A/B 保真对比' }));
    await waitFor(() => {
      expect(screen.getByTestId('ab-overlap-score')).toHaveTextContent('重合度 32.0%');
    });
    expect(screen.getByTestId('ab-token-savings')).toHaveTextContent('0 tok（候选未通过门禁，未采纳）');
    expect(screen.getByTestId('ab-net-usd-delta').className).toContain('text-[var(--text-muted)]');
    expect(screen.getByTestId('ab-net-usd-delta').className).not.toContain('text-[var(--status-ok)]');
    expect(screen.queryByText('真实 A/B 保真对比完成')).not.toBeInTheDocument();
  });
});
