import { act, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HealthResponse } from '../../api/types';
import { LowPowerProvider } from '../../runtime/LowPowerContext';
import { RuntimeProvider, useRuntime } from '../../runtime/RuntimeContext';
import OfflineBanner from './OfflineBanner';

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

function OfflineTrigger() {
  const { reportConnectivityFailure } = useRuntime();
  return (
    <button type="button" onClick={() => reportConnectivityFailure('connection refused')}>
      go-offline
    </button>
  );
}

describe('OfflineBanner copy timer lifecycle', () => {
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

    const { unmount } = render(
      <LowPowerProvider>
        <RuntimeProvider initialHealth={makeHealth()} disableAutoPolling>
          <OfflineBanner />
          <OfflineTrigger />
        </RuntimeProvider>
      </LowPowerProvider>,
    );

    fireEvent.click(screen.getByRole('button', { name: 'go-offline' }));
    fireEvent.click(screen.getByRole('button', { name: /查看诊断/ }));

    // First copy click at t=0
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /复制诊断命令/ }));
      await Promise.resolve();
    });
    expect(screen.getByRole('button', { name: /已复制/ })).toBeInTheDocument();

    // Advance 1000ms and re-click copy; first timer must be cleared so t=2000ms stays copied.
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: /已复制/ }));
      await Promise.resolve();
    });
    expect(clearTimeoutSpy).toHaveBeenCalledTimes(1);

    act(() => {
      vi.advanceTimersByTime(1000);
    });
    // t=2000ms (1000ms since 2nd click): still copied!
    expect(screen.getByRole('button', { name: /已复制/ })).toBeInTheDocument();

    // Unmounting while timer is active must clear the pending timer.
    const clearsBeforeUnmount = clearTimeoutSpy.mock.calls.length;
    unmount();
    expect(clearTimeoutSpy.mock.calls.length).toBeGreaterThan(clearsBeforeUnmount);
  });
});
