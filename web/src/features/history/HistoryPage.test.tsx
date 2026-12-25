import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../api/client';
import type { AuditHistoryEntry, AuditHistoryResponse, HealthResponse, RequestMetering } from '../../api/types';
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

  it('groups multi-block history requests while keeping 6 <th> columns, flat child <tr> expansion, lazy sibling switching with abort, and S7-UI-05 close/reopen cache clear', async () => {
    const sharedMetering: RequestMetering = {
      original_tokens: 3000,
      sent_tokens: 1800,
      saved_tokens: 1200,
      candidate_tokens: 1800,
      compiler_input_tokens: 0,
      compiler_output_tokens: 0,
      validator_input_tokens: 0,
      validator_output_tokens: 0,
      precision: 'exact',
      gross_saved_usd: 0.008,
      compiler_cost_usd: 0,
      validator_cost_usd: 0,
      net_saved_usd: 0.008,
    };

    const sibTools: AuditHistoryEntry = {
      id: '1700-22',
      request_id: 'req-hist-grp',
      created_at: '2026-12-17T08:10:02Z',
      unix_ts: 1700000202,
      timestamp: '2026-12-17 08:10:02',
      source: 'proxy',
      protocol: 'anthropic',
      client_name: 'Claude Code',
      role: 'tools',
      decision: 'local_fast',
      strategy: 'local_tool_schema',
      saved_tokens: 400,
      original_tokens: 1000,
      compiled_tokens: 600,
      ratio: '文本 Token（精确）1000→600 (减少40.0%)',
      elapsed_ms: 4,
      text_omitted: true,
      original: '',
      compiled: '',
      metering: sharedMetering,
    };
    const sibSystem: AuditHistoryEntry = {
      id: '1700-21',
      request_id: 'req-hist-grp',
      created_at: '2026-12-17T08:10:01Z',
      unix_ts: 1700000201,
      timestamp: '2026-12-17 08:10:01',
      source: 'proxy',
      protocol: 'anthropic',
      client_name: 'Claude Code',
      role: 'system',
      decision: 'adopted',
      strategy: 'llm_compile',
      saved_tokens: 800,
      original_tokens: 2000,
      compiled_tokens: 1200,
      ratio: '文本 Token（精确）2000→1200 (减少40.0%)',
      elapsed_ms: 130,
      text_omitted: true,
      original: '',
      compiled: '',
      metering: sharedMetering,
    };

    vi.spyOn(apiClient, 'getHistory').mockResolvedValueOnce(makeHistoryResponse([sibTools, sibSystem]));

    const pendingSignals: AbortSignal[] = [];
    const detailSpy = vi.spyOn(apiClient, 'getHistoryDetail').mockImplementation((id, signal) => {
      if (signal) pendingSignals.push(signal);
      if (id === '1700-21') {
        return Promise.resolve({
          entry: {
            ...sibSystem,
            text_omitted: false,
            original: 'History system original body',
            compiled: 'History system compiled body',
          },
        });
      }
      return Promise.resolve({
        entry: {
          ...sibTools,
          text_omitted: false,
          original: 'History tools original body',
          compiled: 'History tools compiled body',
        },
      });
    });

    const { container } = render(
      <ToastProvider>
        <HistoryPage health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    const groupRow = await screen.findByTestId('history-request-group');
    // S9 P2#11: preserve exact 6 <th> columns
    expect(container.querySelectorAll('th')).toHaveLength(6);
    expect(groupRow).toHaveTextContent('2 块');
    expect(groupRow).toHaveTextContent('-1200');
    expect(groupRow).toHaveTextContent('130 ms');

    // Expand inline child <tr> sub-rows via chevron button
    const toggleBtn = within(groupRow).getByRole('button', { name: /展开请求 req-hist-grp/ });
    expect(toggleBtn).toHaveAttribute('aria-expanded', 'false');
    expect(toggleBtn.className).toContain('shrink-0');

    // Wave 64 Bug #1 mobile geometry guards: date prefix hides below sm, timestamp truncates inside min-w-0,
    // and both chevron and "N 块" badge keep shrink-0 so the badge is never clipped at 390px.
    const groupTimeCell = groupRow.querySelector('td:first-child') as HTMLElement;
    expect(groupTimeCell.className).toContain('min-w-0');
    expect(groupTimeCell.className).not.toContain('truncate');
    const blockBadge = within(groupTimeCell).getByText('2 块');
    expect(blockBadge.className).toContain('shrink-0');
    const groupDatePrefix = within(groupTimeCell).getByText('12-17');
    expect(groupDatePrefix.className).toContain('hidden');
    expect(groupDatePrefix.className).toContain('sm:inline');
    expect(groupDatePrefix.parentElement?.className).toContain('min-w-0');
    expect(groupDatePrefix.parentElement?.className).toContain('truncate');

    fireEvent.click(toggleBtn);
    expect(toggleBtn).toHaveAttribute('aria-expanded', 'true');

    const childRows = container.querySelectorAll('tr[data-group-child="req:req-hist-grp"]');
    expect(childRows).toHaveLength(2);
    expect(childRows[0]).toHaveTextContent('system');
    expect(childRows[0]).toHaveTextContent('-800');
    expect(childRows[1]).toHaveTextContent('tools');
    expect(childRows[1]).toHaveTextContent('-400');
    const childTimeCell = childRows[0].querySelector('td:first-child') as HTMLElement;
    const childDatePrefix = within(childTimeCell).getByText('12-17');
    expect(childDatePrefix.className).toContain('hidden');
    expect(childDatePrefix.className).toContain('sm:inline');

    // Open inspector on grouped request -> fetches system detail, then switch to tools -> fetches tools detail
    fireEvent.click(within(groupRow).getByRole('button', { name: '查看 1700-21 对比详情' }));
    const dialog = await screen.findByRole('dialog', { name: '历史审计详情' });
    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledWith('1700-21', expect.any(AbortSignal));
      expect(dialog).toHaveTextContent('History system original body');
    });

    const switcher = within(dialog).getByTestId('inspector-sibling-switcher');
    fireEvent.click(within(switcher).getByRole('button', { name: /tools/ }));
    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledWith('1700-22', expect.any(AbortSignal));
      expect(dialog).toHaveTextContent('History tools original body');
    });

    // Switching back to system while drawer stays open reuses per-drawer cache (no 3rd fetch)
    fireEvent.click(within(switcher).getByRole('button', { name: /system/ }));
    await waitFor(() => {
      expect(dialog).toHaveTextContent('History system original body');
    });
    expect(detailSpy).toHaveBeenCalledTimes(2);

    // S7-UI-05: Closing drawer clears per-drawer cache, so reopening refetches 1700-21
    fireEvent.click(within(dialog).getByRole('button', { name: '关闭详情抽屉' }));
    fireEvent.click(within(groupRow).getByRole('button', { name: '查看 1700-21 对比详情' }));
    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledTimes(3);
    });

    // Switch to flat mode ("按块展开") renders both blocks as standalone rows without group header
    fireEvent.click(screen.getByRole('button', { name: '关闭详情抽屉' }));
    fireEvent.click(screen.getByRole('button', { name: '按块展开' }));
    expect(screen.queryByTestId('history-request-group')).not.toBeInTheDocument();
  });

  it('aborts in-flight sibling detail fetch when switching back or closing drawer', async () => {
    const sib1: AuditHistoryEntry = {
      id: '1700-31',
      request_id: 'req-hist-abort',
      created_at: '2026-12-17T08:20:01Z',
      unix_ts: 1700000301,
      timestamp: '2026-12-17 08:20:01',
      source: 'proxy',
      protocol: 'openai',
      role: 'system',
      decision: 'adopted',
      text_omitted: false,
      original: 'Inline system original',
      compiled: 'Inline system compiled',
    };
    const sib2: AuditHistoryEntry = {
      id: '1700-32',
      request_id: 'req-hist-abort',
      created_at: '2026-12-17T08:20:02Z',
      unix_ts: 1700000302,
      timestamp: '2026-12-17 08:20:02',
      source: 'proxy',
      protocol: 'openai',
      role: 'user',
      decision: 'local_fast',
      text_omitted: true,
      original: '',
      compiled: '',
    };

    let siblingSignal: AbortSignal | undefined;
    vi.spyOn(apiClient, 'getHistory').mockResolvedValueOnce(makeHistoryResponse([sib2, sib1]));
    vi.spyOn(apiClient, 'getHistoryDetail').mockImplementation((_id, signal) => {
      siblingSignal = signal;
      return new Promise(() => {});
    });

    render(
      <ToastProvider>
        <HistoryPage health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    const groupRow = await screen.findByTestId('history-request-group');
    fireEvent.click(within(groupRow).getByRole('button', { name: '查看 1700-31 对比详情' }));
    const dialog = await screen.findByRole('dialog', { name: '历史审计详情' });
    const switcher = within(dialog).getByTestId('inspector-sibling-switcher');

    // Click lazy sibling -> starts in-flight fetch & renders diff-only skeleton
    fireEvent.click(within(switcher).getByRole('button', { name: /user/ }));
    await waitFor(() => {
      expect(siblingSignal).toBeDefined();
      expect(within(dialog).getByTestId('inspector-sibling-loading')).toBeInTheDocument();
    });
    expect(siblingSignal?.aborted).toBe(false);

    // Close drawer -> aborts in-flight sibling fetch immediately
    fireEvent.click(within(dialog).getByRole('button', { name: '关闭详情抽屉' }));
    expect(siblingSignal?.aborted).toBe(true);
  });
});
