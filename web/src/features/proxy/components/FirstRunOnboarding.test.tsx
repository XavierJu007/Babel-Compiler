import { act, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HealthResponse } from '../../../api/types';
import { ToastProvider } from '../../../components/ui/ToastProvider';
import { LowPowerProvider } from '../../../runtime/LowPowerContext';
import { RuntimeProvider } from '../../../runtime/RuntimeContext';
import FirstRunOnboarding from './FirstRunOnboarding';

function makeHealth(): HealthResponse {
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
    profile: {} as HealthResponse['profile'],
    cache: { entries: 0, bytes: 0 },
  };
}

describe('FirstRunOnboarding copy timer lifecycle', () => {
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
});
