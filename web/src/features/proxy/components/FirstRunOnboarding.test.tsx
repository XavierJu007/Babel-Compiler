import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../../api/client';
import type { HealthResponse } from '../../../api/types';
import { ToastProvider } from '../../../components/ui/ToastProvider';
import { LowPowerProvider } from '../../../runtime/LowPowerContext';
import { RuntimeProvider } from '../../../runtime/RuntimeContext';
import FirstRunOnboarding from './FirstRunOnboarding';

function makeHealth(overrides: Partial<HealthResponse> = {}): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.3.0',
    circuit: { state: 'CLOSED' },
    concurrency: { limit: 4, in_flight: 0 },
    adaptive_concurrency: {},
    proxy_speed: {} as HealthResponse['proxy_speed'],
    metrics: {} as HealthResponse['metrics'],
    roi: {} as HealthResponse['roi'],
    breakdown: { by_role: {}, by_protocol: {} },
    profile: {
      name: 'main',
      model: '',
      upstream_anthropic: 'https://api.anthropic.com',
      upstream_openai: 'https://api.openai.com/v1',
      upstream_gemini: '',
    } as HealthResponse['profile'],
    cache: { entries: 0, bytes: 0 },
    ...overrides,
  };
}

describe('FirstRunOnboarding', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: vi.fn().mockResolvedValue(undefined) },
    });
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it('clears previous 1800ms copy timer on rapid re-clicks and cleans up on unmount', async () => {
    vi.useFakeTimers();
    const clearTimeoutSpy = vi.spyOn(window, 'clearTimeout');

    const health = makeHealth();
    const { unmount } = render(
      <ToastProvider>
        <LowPowerProvider>
          <RuntimeProvider initialHealth={health} disableAutoPolling>
            <FirstRunOnboarding health={health} />
          </RuntimeProvider>
        </LowPowerProvider>
      </ToastProvider>,
    );

    const copyBtn = screen.getByRole('button', { name: '复制' });

    // First copy click at t=0
    await act(async () => {
      fireEvent.click(copyBtn);
      await Promise.resolve();
    });
    expect(screen.getByRole('button', { name: '已复制' })).toBeInTheDocument();

    // Advance 1000ms and click again; previous timer must be cleared.
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    const clearsBeforeSecond = clearTimeoutSpy.mock.calls.length;
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: '已复制' }));
      await Promise.resolve();
    });
    expect(clearTimeoutSpy.mock.calls.length).toBeGreaterThan(clearsBeforeSecond);

    // Advance 1000ms (t=2000ms, only 1000ms after 2nd click): must still show 已复制!
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    expect(screen.getByRole('button', { name: '已复制' })).toBeInTheDocument();

    // Unmounting while timer is pending must clear it.
    const clearsBeforeUnmount = clearTimeoutSpy.mock.calls.length;
    unmount();
    expect(clearTimeoutSpy.mock.calls.length).toBeGreaterThan(clearsBeforeUnmount);
  });

  it('renders guided 3-step live verification stepper with inline upstream & compiler probes and diagnostics toggle', async () => {
    const testUpstreamSpy = vi
      .spyOn(apiClient, 'testUpstream')
      .mockResolvedValueOnce({
        ok: true,
        test_kind: 'upstream',
        protocol: 'anthropic',
        configured: true,
        reachable: true,
        auth_checked: false,
        status_code: 200,
        latency_ms: 42,
        target_url: 'https://api.anthropic.com',
        detail: 'Anthropic 上游连通可达',
      })
      .mockResolvedValueOnce({
        ok: false,
        test_kind: 'upstream',
        protocol: 'openai',
        configured: true,
        reachable: false,
        auth_checked: false,
        status_code: 502,
        latency_ms: 88,
        target_url: 'https://api.openai.com/v1',
        detail: '无法连接到 OpenAI 上游',
        hint: '请检查代理或中转站地址',
      });

    const testCompilerSpy = vi
      .spyOn(apiClient, 'testCompiler')
      .mockResolvedValueOnce({
        ok: true,
        test_kind: 'compiler',
        detail: '200 OK',
        latency_ms: 63,
        status_code: 200,
        target_url: 'https://api.deepseek.com/chat/completions',
        model: 'deepseek-chat',
      })
      .mockRejectedValueOnce(new Error('编译模型鉴权失败 (401)'));

    const health = makeHealth();
    render(
      <ToastProvider>
        <LowPowerProvider>
          <RuntimeProvider initialHealth={health} disableAutoPolling>
            <FirstRunOnboarding health={health} />
          </RuntimeProvider>
        </LowPowerProvider>
      </ToastProvider>,
    );

    const stepper = screen.getByTestId('onboarding-verification-stepper');
    const step1 = within(stepper).getByTestId('onboarding-step-upstream');
    const step2 = within(stepper).getByTestId('onboarding-step-compiler');
    const step3 = within(stepper).getByTestId('onboarding-step-traffic');

    // Initial states: Step 1 untested, Step 2 optional local-only, Step 3 listening
    expect(step1).toHaveAttribute('data-step-status', 'untested');
    expect(step1).toHaveTextContent('未测试');
    expect(step2).toHaveAttribute('data-step-status', 'optional');
    expect(step2).toHaveTextContent('可选 · 仅本地无损');
    expect(step3).toHaveAttribute('data-step-status', 'listening');
    expect(within(step3).getByTestId('onboarding-traffic-readiness')).toHaveTextContent(/等待第一条客户端请求/);

    // Step 1 inline trigger -> pass for anthropic
    fireEvent.click(within(step1).getByRole('button', { name: '测试上游连通' }));
    await waitFor(() => {
      expect(testUpstreamSpy).toHaveBeenCalledWith(
        { protocol: 'anthropic', profile_name: 'main' },
        expect.any(AbortSignal),
      );
      expect(step1).toHaveAttribute('data-step-status', 'passed');
    });
    expect(within(step1).getByTestId('onboarding-upstream-result')).toHaveTextContent('Anthropic 上游连通可达');
    expect(within(step1).getByTestId('onboarding-upstream-result')).toHaveTextContent('42 ms');

    // Switch client to Codex (openai protocol) -> Step 1 resets to untested for openai, then fails cleanly
    fireEvent.click(screen.getByRole('button', { name: 'Codex' }));
    expect(step1).toHaveAttribute('data-step-status', 'untested');
    fireEvent.click(within(step1).getByRole('button', { name: '测试上游连通' }));
    await waitFor(() => {
      expect(testUpstreamSpy).toHaveBeenLastCalledWith(
        { protocol: 'openai', profile_name: 'main' },
        expect.any(AbortSignal),
      );
      expect(step1).toHaveAttribute('data-step-status', 'failed');
    });
    expect(within(step1).getByTestId('onboarding-upstream-result')).toHaveTextContent('无法连接到 OpenAI 上游');
    expect(within(step1).getByTestId('onboarding-upstream-result')).toHaveTextContent('请检查代理或中转站地址');

    // Step 2 inline compiler probe -> pass, then failure on re-probe
    fireEvent.click(within(step2).getByRole('button', { name: '探测编译器' }));
    await waitFor(() => {
      expect(testCompilerSpy).toHaveBeenCalledTimes(1);
      expect(testCompilerSpy).toHaveBeenCalledWith({ profile_name: 'main' }, expect.any(AbortSignal));
      expect(step2).toHaveAttribute('data-step-status', 'passed');
    });
    expect(within(step2).getByTestId('onboarding-compiler-result')).toHaveTextContent('deepseek-chat');
    expect(within(step2).getByTestId('onboarding-compiler-result')).toHaveTextContent('63 ms');

    fireEvent.click(within(step2).getByRole('button', { name: '探测编译器' }));
    await waitFor(() => {
      expect(testCompilerSpy).toHaveBeenCalledTimes(2);
      expect(step2).toHaveAttribute('data-step-status', 'failed');
    });
    expect(within(step2).getByTestId('onboarding-compiler-result')).toHaveTextContent('编译模型鉴权失败 (401)');

    // Step 3 keeps ProxyDiagnosticsPanel toggle accessible
    fireEvent.click(within(step3).getByRole('button', { name: '检查连接' }));
    expect(await screen.findByTestId('decoupled-test-panel')).toBeInTheDocument();
  });

  it('aborts in-flight upstream and compiler probes cleanly on unmount (P1-12)', async () => {
    const signals: AbortSignal[] = [];
    vi.spyOn(apiClient, 'testUpstream').mockImplementation(
      (_payload, signal) =>
        new Promise((_resolve, reject) => {
          if (signal) {
            signals.push(signal);
            signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
          }
        }),
    );
    vi.spyOn(apiClient, 'testCompiler').mockImplementation(
      (_payload, signal) =>
        new Promise((_resolve, reject) => {
          if (signal) {
            signals.push(signal);
            signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')));
          }
        }),
    );

    const health = makeHealth();
    const { unmount } = render(
      <ToastProvider>
        <LowPowerProvider>
          <RuntimeProvider initialHealth={health} disableAutoPolling>
            <FirstRunOnboarding health={health} />
          </RuntimeProvider>
        </LowPowerProvider>
      </ToastProvider>,
    );

    fireEvent.click(screen.getByRole('button', { name: '测试上游连通' }));
    fireEvent.click(screen.getByRole('button', { name: '探测编译器' }));

    expect(signals).toHaveLength(2);
    expect(signals[0].aborted).toBe(false);
    expect(signals[1].aborted).toBe(false);

    unmount();

    expect(signals[0].aborted).toBe(true);
    expect(signals[1].aborted).toBe(true);
  });

  it('prevents duplicate concurrent probes and isolates protocol results across Claude -> Codex -> Claude switches (P1-12)', async () => {
    let resolveAnthropic!: (v: Awaited<ReturnType<typeof apiClient.testUpstream>>) => void;
    let resolveOpenAI!: (v: Awaited<ReturnType<typeof apiClient.testUpstream>>) => void;

    const testUpstreamSpy = vi.spyOn(apiClient, 'testUpstream').mockImplementation((payload) => {
      if (payload.protocol === 'anthropic') {
        return new Promise((res) => {
          resolveAnthropic = res;
        });
      }
      return new Promise((res) => {
        resolveOpenAI = res;
      });
    });

    const health = makeHealth();
    render(
      <ToastProvider>
        <LowPowerProvider>
          <RuntimeProvider initialHealth={health} disableAutoPolling>
            <FirstRunOnboarding health={health} />
          </RuntimeProvider>
        </LowPowerProvider>
      </ToastProvider>,
    );

    const step1 = screen.getByTestId('onboarding-step-upstream');
    const getProbeBtn = () => within(step1).getByRole('button', { name: '测试上游连通' });

    // Start Anthropic probe
    fireEvent.click(getProbeBtn());
    expect(testUpstreamSpy).toHaveBeenCalledTimes(1);
    expect(getProbeBtn()).toBeDisabled();

    // Switch to Codex (OpenAI) -> OpenAI is independent and not busy; launch OpenAI probe
    fireEvent.click(screen.getByRole('button', { name: 'Codex' }));
    expect(getProbeBtn()).not.toBeDisabled();
    fireEvent.click(getProbeBtn());
    expect(testUpstreamSpy).toHaveBeenCalledTimes(2);
    expect(getProbeBtn()).toBeDisabled();

    // Switch back to Claude while Anthropic probe is STILL in flight -> button MUST stay disabled (no duplicate probe!)
    fireEvent.click(screen.getByRole('button', { name: 'Claude Code' }));
    expect(getProbeBtn()).toBeDisabled();
    fireEvent.click(getProbeBtn());
    expect(testUpstreamSpy).toHaveBeenCalledTimes(2);

    // OpenAI probe resolves while viewing Claude -> must NOT pollute Anthropic step status
    await act(async () => {
      resolveOpenAI({
        ok: false,
        test_kind: 'upstream',
        protocol: 'openai',
        configured: true,
        reachable: false,
        auth_checked: false,
        status_code: 502,
        latency_ms: 55,
        target_url: 'https://api.openai.com/v1',
        detail: 'OpenAI 不可达',
      });
      await Promise.resolve();
    });
    expect(step1).toHaveAttribute('data-step-status', 'untested');
    expect(getProbeBtn()).toBeDisabled();

    // Anthropic probe resolves -> Claude shows passed and unlocks cleanly
    await act(async () => {
      resolveAnthropic({
        ok: true,
        test_kind: 'upstream',
        protocol: 'anthropic',
        configured: true,
        reachable: true,
        auth_checked: false,
        status_code: 200,
        latency_ms: 31,
        target_url: 'https://api.anthropic.com',
        detail: 'Anthropic 连通正常',
      });
      await Promise.resolve();
    });

    await waitFor(() => {
      expect(step1).toHaveAttribute('data-step-status', 'passed');
      expect(getProbeBtn()).not.toBeDisabled();
    });
    expect(within(step1).getByTestId('onboarding-upstream-result')).toHaveTextContent('Anthropic 连通正常');

    // Switching to Codex shows OpenAI's own isolated failed result
    fireEvent.click(screen.getByRole('button', { name: 'Codex' }));
    expect(step1).toHaveAttribute('data-step-status', 'failed');
    expect(within(step1).getByTestId('onboarding-upstream-result')).toHaveTextContent('OpenAI 不可达');
  });

  it('treats default profile.model without compiler_profile.configured or has_api_key as unconfigured/optional (P1-12)', () => {
    const healthWithDefaultModel = makeHealth({
      profile: {
        ...makeHealth().profile,
        model: 'deepseek-chat',
      },
    });

    const { rerender } = render(
      <ToastProvider>
        <LowPowerProvider>
          <RuntimeProvider initialHealth={healthWithDefaultModel} disableAutoPolling>
            <FirstRunOnboarding health={healthWithDefaultModel} />
          </RuntimeProvider>
        </LowPowerProvider>
      </ToastProvider>,
    );

    const step2 = screen.getByTestId('onboarding-step-compiler');
    expect(step2).toHaveAttribute('data-step-status', 'optional');
    expect(step2).toHaveTextContent('可选 · 仅本地无损');

    // Explicit compiler_profile.configured=true marks compiler configured (untested until probed)
    const configuredHealth = makeHealth({
      compiler_profile: {
        name: 'main',
        base_url: 'https://api.deepseek.com/chat/completions',
        model: 'deepseek-chat',
        configured: true,
        validation_mode: 'compare',
        reader_profile: '',
        audit_profile: '',
        fallback_profile: '',
        disable_thinking: true,
        reasoning_effort: '',
        compiler_input_usd_per_1m: 0.14,
        compiler_output_usd_per_1m: 0.28,
      },
    });
    rerender(
      <ToastProvider>
        <LowPowerProvider>
          <RuntimeProvider initialHealth={configuredHealth} disableAutoPolling>
            <FirstRunOnboarding health={configuredHealth} />
          </RuntimeProvider>
        </LowPowerProvider>
      </ToastProvider>,
    );
    expect(screen.getByTestId('onboarding-step-compiler')).toHaveAttribute('data-step-status', 'untested');
    expect(screen.getByTestId('onboarding-step-compiler')).toHaveTextContent('未探测');
  });
});
