import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../api/client';
import type { AuditHistoryEntry, AuditHistoryResponse, HealthResponse } from '../../api/types';
import { ToastProvider } from '../../components/ui/ToastProvider';
import HistoryPage from './HistoryPage';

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

function makeHistoryResponse(entries: AuditHistoryEntry[]): AuditHistoryResponse {
  return {
    entries,
    pagination: {
      page: 1,
      page_size: 20,
      total_entries: entries.length,
      filtered_total: entries.length,
      total_pages: 1,
    },
    summary: {
      total: entries.length,
      proxy_count: entries.length,
      compile_count: 0,
      adopted_count: entries.length,
      local_count: 0,
      dry_run_count: 0,
      error_count: 0,
      failed_count: 0,
      saved_tokens: 400,
      orig_tokens: 1000,
      retention_days: 30,
    },
    storage: {
      entries: entries.length,
      unique_bytes: 2048,
      dedup_saved_bytes: 512,
      persisted: true,
    },
  };
}

describe('HistoryPage lifecycle regressions', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('aborts in-flight detail fetch for Entry A when fast-path Entry B is clicked so A never overwrites B', async () => {
    const entryA: AuditHistoryEntry = {
      id: 'aud-a-async',
      created_at: '2026-12-17T00:01:00Z',
      unix_ts: 1700000060,
      timestamp: '2026-12-17 00:01:00',
      source: 'proxy',
      protocol: 'anthropic',
      role: 'system',
      decision: 'adopted',
      saved_tokens: 200,
      ratio: '-40.0%',
      elapsed_ms: 120,
      text_omitted: true,
      original_chars: 300,
      compiled_chars: 180,
      original: '',
      compiled: '',
    };
    const entryB: AuditHistoryEntry = {
      id: 'aud-b-fast',
      created_at: '2026-12-17T00:02:00Z',
      unix_ts: 1700000120,
      timestamp: '2026-12-17 00:02:00',
      source: 'proxy',
      protocol: 'openai',
      role: 'system',
      decision: 'adopted',
      saved_tokens: 200,
      ratio: '-50.0%',
      elapsed_ms: 80,
      text_omitted: false,
      original: 'Entry B inline original prompt',
      compiled: 'Entry B inline compiled prompt',
    };

    let resolveA!: (val: { entry: AuditHistoryEntry }) => void;
    let signalA: AbortSignal | undefined;

    vi.spyOn(apiClient, 'getHistory').mockResolvedValueOnce(makeHistoryResponse([entryA, entryB]));
    const detailSpy = vi.spyOn(apiClient, 'getHistoryDetail').mockImplementation((_id, signal) => {
      signalA = signal;
      return new Promise((resolve) => {
        resolveA = resolve;
      });
    });

    render(
      <ToastProvider>
        <HistoryPage health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    const viewA = await screen.findByRole('button', { name: '查看 aud-a-async 对比详情' });
    const viewB = screen.getByRole('button', { name: '查看 aud-b-fast 对比详情' });

    // Click A (async fetch starts), then immediately click B (fast-path inline entry).
    fireEvent.click(viewA);
    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledWith('aud-a-async', expect.any(AbortSignal));
    });
    expect(signalA?.aborted).toBe(false);

    fireEvent.click(viewB);

    // Clicking fast-path B must immediately abort A's in-flight request and display B.
    expect(signalA?.aborted).toBe(true);
    const dialog = await screen.findByRole('dialog', { name: '历史审计详情' });
    expect(within(dialog).getByText('aud-b-fast')).toBeInTheDocument();

    // Now resolve A's stale promise even after abort: B MUST NOT be overwritten!
    await act(async () => {
      resolveA({
        entry: {
          ...entryA,
          text_omitted: false,
          original: 'Stale Entry A original text that must not appear',
          compiled: 'Stale Entry A compiled text',
        },
      });
      await Promise.resolve();
    });

    expect(within(dialog).getByText('aud-b-fast')).toBeInTheDocument();
    expect(within(dialog).queryByText('aud-a-async')).not.toBeInTheDocument();
  });

  it('aborts in-flight detail fetch when closing the inspector drawer', async () => {
    const entryA: AuditHistoryEntry = {
      id: 'aud-close-async',
      created_at: '2026-12-17T00:03:00Z',
      unix_ts: 1700000180,
      timestamp: '2026-12-17 00:03:00',
      source: 'proxy',
      protocol: 'anthropic',
      role: 'system',
      decision: 'adopted',
      text_omitted: true,
      original: '',
      compiled: '',
    };

    let signalA: AbortSignal | undefined;
    vi.spyOn(apiClient, 'getHistory').mockResolvedValueOnce(makeHistoryResponse([entryA]));
    vi.spyOn(apiClient, 'getHistoryDetail').mockImplementation((_id, signal) => {
      signalA = signal;
      return new Promise(() => {});
    });

    render(
      <ToastProvider>
        <HistoryPage health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    const viewA = await screen.findByRole('button', { name: '查看 aud-close-async 对比详情' });
    fireEvent.click(viewA);
    await waitFor(() => {
      expect(signalA).toBeDefined();
    });
    expect(signalA?.aborted).toBe(false);

    // Close drawer via Escape -> onClose must abort the in-flight detail request.
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '历史审计详情' })).not.toBeInTheDocument();
    });
    expect(signalA?.aborted).toBe(true);
  });

  it('safely ignores invalid protocol or malformed JSON in babel:history_drilldown_filter and removes the key', async () => {
    sessionStorage.setItem(
      'babel:history_drilldown_filter',
      JSON.stringify({ protocol: 'invalid_proto', query: 'claude-sonnet-4', label: '上游模型 · claude-sonnet-4' }),
    );
    const getHistorySpy = vi.spyOn(apiClient, 'getHistory').mockResolvedValue(makeHistoryResponse([]));

    const { unmount } = render(
      <ToastProvider>
        <HistoryPage health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(getHistorySpy).toHaveBeenCalledWith(
        expect.objectContaining({ protocol: undefined, q: 'claude-sonnet-4' }),
        expect.any(AbortSignal),
      );
    });
    expect(sessionStorage.getItem('babel:history_drilldown_filter')).toBeNull();
    expect(screen.getByTestId('history-drilldown-banner')).toHaveTextContent('来自节省看板下钻: 上游模型 · claude-sonnet-4');
    unmount();

    // Malformed JSON should not crash and should be cleaned up.
    sessionStorage.setItem('babel:history_drilldown_filter', '{not-json');
    render(
      <ToastProvider>
        <HistoryPage health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );
    await waitFor(() => {
      expect(sessionStorage.getItem('babel:history_drilldown_filter')).toBeNull();
    });
    expect(screen.queryByTestId('history-drilldown-banner')).not.toBeInTheDocument();
  });
});
