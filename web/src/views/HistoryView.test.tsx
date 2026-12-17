import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { BabelApiError, apiClient } from '../api/client';
import type { AuditHistoryEntry, AuditHistoryResponse, HealthResponse } from '../api/types';
import { ToastProvider } from '../components/ui/ToastProvider';
import HistoryView from './HistoryView';

function makeHealth(): HealthResponse {
  return {
    status: 'ok',
    version: 'v2.8.0',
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

function makeHistoryResponse(entries: AuditHistoryEntry[], page = 1, totalPages = 1): AuditHistoryResponse {
  return {
    entries,
    pagination: {
      page,
      page_size: 20,
      total_entries: entries.length,
      filtered_total: entries.length,
      total_pages: totalPages,
    },
    summary: {
      total: 3,
      proxy_count: 2,
      compile_count: 1,
      adopted_count: 2,
      local_count: 1,
      dry_run_count: 0,
      error_count: 0,
      failed_count: 0,
      saved_tokens: 1800,
      orig_tokens: 3000,
      retention_days: 30,
    },
    storage: {
      entries: 3,
      unique_bytes: 4096,
      dedup_saved_bytes: 2048,
      persisted: true,
    },
  };
}

describe('HistoryView', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('supports filters, page size selection, lazy detail DiffViewer drawer, and safe clear confirmation', async () => {
    const summaryEntry: AuditHistoryEntry = {
      id: 'aud-1',
      created_at: '2026-12-12T00:00:00Z',
      unix_ts: 1700000000,
      timestamp: '2026-12-12 00:00:00',
      source: 'proxy',
      protocol: 'anthropic',
      role: 'system',
      decision: 'adopted',
      saved_tokens: 900,
      ratio: '-60.0%',
      elapsed_ms: 210,
      text_omitted: true,
      original_chars: 250,
      compiled_chars: 100,
      original: '',
      compiled: '',
    };

    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    });

    const getHistoryMock = vi.spyOn(apiClient, 'getHistory').mockResolvedValue(makeHistoryResponse([summaryEntry]));
    const detailSpy = vi.spyOn(apiClient, 'getHistoryDetail').mockResolvedValueOnce({
      entry: {
        ...summaryEntry,
        text_omitted: false,
        original: 'Original system instructions for testing',
        compiled: 'Original system rules for verify',
      },
    });
    const clearSpy = vi.spyOn(apiClient, 'clearHistory').mockResolvedValueOnce({ status: 'cleared' });

    render(
      <ToastProvider>
        <HistoryView health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    // Open lazy detail drawer
    const viewBtn = await screen.findByRole('button', { name: '查看 aud-1 对比详情' });
    fireEvent.click(viewBtn);

    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledWith('aud-1', expect.any(AbortSignal));
    });
    const dialog = await screen.findByRole('dialog', { name: '历史审计详情' });
    expect(dialog.parentElement?.parentElement).toBe(document.body);
    expect(dialog.parentElement).toHaveClass('z-50');
    expect(dialog.querySelectorAll('[data-diff-token="remove"]').length).toBeGreaterThan(0);
    expect(dialog.querySelectorAll('[data-diff-token="add"]').length).toBeGreaterThan(0);

    // Copy diagnostics triggers ToastProvider
    fireEvent.click(within(dialog).getByRole('button', { name: /复制脱敏诊断/ }));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledTimes(1);
    });
    expect(await screen.findByText('已复制 aud-1 脱敏诊断 JSON')).toBeInTheDocument();

    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '历史审计详情' })).not.toBeInTheDocument();
    });

    // Change page size to 50 and filter by source=compile
    fireEvent.change(screen.getByLabelText('每页条数'), { target: { value: '50' } });
    fireEvent.change(screen.getByLabelText('来源筛选'), { target: { value: 'compile' } });

    await waitFor(() => {
      expect(getHistoryMock).toHaveBeenCalledWith(
        expect.objectContaining({ page: 1, page_size: 50, source: 'compile' }),
        expect.any(AbortSignal),
      );
    });

    // Safe ConfirmDialog delete confirmation + toast
    fireEvent.click(screen.getByRole('button', { name: /清空历史/ }));
    const confirmDialog = await screen.findByRole('dialog', { name: '清空持久化历史记录' });
    fireEvent.click(within(confirmDialog).getByRole('button', { name: '确认清空' }));
    await waitFor(() => {
      expect(clearSpy).toHaveBeenCalledTimes(1);
    });
    expect(await screen.findByText('已清空持久化历史记录')).toBeInTheDocument();
  });

  it('supports keyboard row navigation (ArrowUp/ArrowDown/Enter/Esc) on history table', async () => {
    const row1: AuditHistoryEntry = {
      id: 'kb-1',
      created_at: '2026-12-12T00:01:00Z',
      unix_ts: 1700000060,
      timestamp: '2026-12-12 00:01:00',
      source: 'proxy',
      protocol: 'openai',
      role: 'system',
      decision: 'adopted',
      original: 'Prompt one',
      compiled: 'Compiled one',
    };
    const row2: AuditHistoryEntry = {
      ...row1,
      id: 'kb-2',
      created_at: '2026-12-12T00:02:00Z',
      original: 'Prompt two',
      compiled: 'Compiled two',
    };

    vi.spyOn(apiClient, 'getHistory').mockResolvedValueOnce(makeHistoryResponse([row1, row2]));

    render(
      <ToastProvider>
        <HistoryView health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    await screen.findByText('12-12 00:01:00');
    const rows = screen.getAllByRole('row').slice(1);
    expect(rows).toHaveLength(2);
    expect(within(rows[0]).getByText('12-12 00:01:00')).toHaveAttribute('title', '2026-12-12T00:01:00Z');

    rows[0].focus();
    fireEvent.keyDown(rows[0], { key: 'ArrowDown' });
    expect(rows[1]).toHaveAttribute('data-selected', 'true');
    expect(rows[1]).not.toHaveAttribute('aria-selected');

    fireEvent.keyDown(rows[1], { key: 'Enter' });
    const dialog = await screen.findByRole('dialog', { name: '历史审计详情' });
    expect(within(dialog).getByText('kb-2')).toBeInTheDocument();

    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '历史审计详情' })).not.toBeInTheDocument();
    });

    fireEvent.keyDown(rows[1], { key: 'ArrowUp' });
    expect(rows[0]).toHaveAttribute('data-selected', 'true');
    fireEvent.keyDown(rows[0], { key: 'Escape' });
    expect(rows[0]).toHaveAttribute('data-selected', 'false');
  });

  it('deduplicates shifted pages during CSV/JSON export and neutralizes CSV formula injection', async () => {
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    const createObjectURL = vi.fn((_blob: Blob) => 'blob:hist');
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: createObjectURL });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() });

    const e1: AuditHistoryEntry = {
      id: 'h-1',
      created_at: '2026-12-12T00:01:00Z',
      unix_ts: 1700000060,
      timestamp: '2026-12-12 00:01:00',
      source: 'proxy',
      protocol: 'openai',
      role: 'user',
      decision: 'adopted',
      original: '=CMD() sk-ant-secret1234567890abcd',
      compiled: '∀cmd',
    };
    const e2: AuditHistoryEntry = { ...e1, id: 'h-2', original: 'safe prompt 2' };
    const e3: AuditHistoryEntry = { ...e1, id: 'h-3', original: 'safe prompt 3' };

    const getHistoryMock = vi.spyOn(apiClient, 'getHistory');
    // Initial view load
    getHistoryMock.mockResolvedValueOnce(makeHistoryResponse([e1], 1, 1));
    // CSV export page 1 & page 2 with overlapping h-2
    getHistoryMock.mockResolvedValueOnce(makeHistoryResponse([e1, e2], 1, 2));
    getHistoryMock.mockResolvedValueOnce(makeHistoryResponse([e2, e3], 2, 2));

    render(<HistoryView health={makeHealth()} authRevision={0} />);
    await screen.findByText('12-12 00:01:00');

    fireEvent.click(screen.getByRole('button', { name: /导出 CSV/ }));

    await waitFor(() => {
      expect(clickSpy).toHaveBeenCalledTimes(1);
    });

    const csvBlob = createObjectURL.mock.calls[0][0] as Blob;
    const csvText = await new Promise<string>((resolve) => {
      const reader = new FileReader();
      reader.onload = () => resolve(String(reader.result || ''));
      reader.readAsText(csvBlob);
    });
    const lines = csvText.trim().split('\n');
    // Header + 3 unique entries (h-2 deduplicated)
    expect(lines).toHaveLength(4);
    expect(csvText).toContain("'=CMD() sk-***[REDACTED]");
    expect(csvText).not.toContain('secret1234567890abcd');
  });

  it('displays 401 auth error notice with retry', async () => {
    vi.spyOn(apiClient, 'getHistory').mockRejectedValueOnce(
      new BabelApiError('需要管理员口令', { status: 401, authRequired: true }),
    );

    render(<HistoryView health={makeHealth()} authRevision={0} />);
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(/管理接口需要鉴权：需要管理员口令/);
  });

  it('closes ConfirmDialog when clearHistory fails so error toast is never trapped behind modal', async () => {
    vi.spyOn(apiClient, 'getHistory').mockResolvedValue(makeHistoryResponse([]));
    vi.spyOn(apiClient, 'clearHistory').mockRejectedValueOnce(new BabelApiError('HTTP 415', { status: 415 }));

    render(
      <ToastProvider>
        <HistoryView health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    fireEvent.click(await screen.findByRole('button', { name: /清空历史/ }));
    const confirmDialog = await screen.findByRole('dialog', { name: '清空持久化历史记录' });
    fireEvent.click(within(confirmDialog).getByRole('button', { name: '确认清空' }));

    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '清空持久化历史记录' })).not.toBeInTheDocument();
    });
    expect(await screen.findByText('清空历史记录失败')).toBeInTheDocument();
  });

  it('aborts in-flight paginated export on unmount without triggering download', async () => {
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    const e1: AuditHistoryEntry = {
      id: 'exp-1',
      created_at: '2026-12-12T00:01:00Z',
      unix_ts: 1700000060,
      timestamp: '2026-12-12 00:01:00',
      source: 'proxy',
      protocol: 'openai',
      role: 'user',
      decision: 'adopted',
      original: 'orig',
      compiled: 'comp',
    };

    let capturedExportSignal: AbortSignal | undefined;
    const getHistoryMock = vi.spyOn(apiClient, 'getHistory');
    getHistoryMock.mockResolvedValueOnce(makeHistoryResponse([e1], 1, 1));
    getHistoryMock.mockImplementationOnce(async (_params, signal) => {
      capturedExportSignal = signal;
      return new Promise<AuditHistoryResponse>(() => {
        // Keep page 1 in-flight until unmount aborts exportAbortRef
      });
    });

    const { unmount } = render(<HistoryView health={makeHealth()} authRevision={0} />);
    await screen.findByText('12-12 00:01:00');

    fireEvent.click(screen.getByRole('button', { name: /导出 JSON/ }));
    await waitFor(() => {
      expect(capturedExportSignal).toBeDefined();
    });

    unmount();
    expect(capturedExportSignal?.aborted).toBe(true);
    expect(clickSpy).not.toHaveBeenCalled();
  });

  it('surfaces honest partial/retry_pending toast when history clear commits to memory but disk fails (P2-03)', async () => {
    vi.spyOn(apiClient, 'getHistory').mockResolvedValue(makeHistoryResponse([]));
    vi.spyOn(apiClient, 'clearHistory').mockResolvedValueOnce({
      status: 'partial',
      memory_cleared: true,
      persistence_committed: false,
      retry_pending: true,
      error: 'rename blocked by directory',
    });

    render(
      <ToastProvider>
        <HistoryView health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );

    fireEvent.click(await screen.findByRole('button', { name: /清空历史/ }));
    const confirmDialog = await screen.findByRole('dialog', { name: '清空持久化历史记录' });
    fireEvent.click(within(confirmDialog).getByRole('button', { name: '确认清空' }));

    expect(await screen.findByText('已清空内存历史记录，磁盘清理待重试')).toBeInTheDocument();
  });

  it('formats compact timestamps with full ISO title, deduplicates Dry-Run tags, and renders <1 ms for local_fast/cached rows (UI-4, UI-6, UI-10)', async () => {
    const dryRunRow: AuditHistoryEntry = {
      id: 'dr-1',
      created_at: '2026-12-17T08:02:05-08:00',
      unix_ts: 1700000100,
      timestamp: '2026-12-17 08:02:05',
      source: 'proxy',
      protocol: 'anthropic',
      role: 'system',
      decision: 'dry_run_would_adopt',
      reason_code: 'dry_run',
      saved_tokens: 0,
      original: '',
      compiled: '',
    };
    const localFastRow: AuditHistoryEntry = {
      id: 'lf-1',
      created_at: '2026-12-17T08:02:06-08:00',
      unix_ts: 1700000101,
      timestamp: '2026-12-17 08:02:06',
      source: 'proxy',
      protocol: 'openai',
      role: 'tool',
      decision: 'local_fast',
      strategy: 'code_block_dedup',
      saved_tokens: 450,
      ratio: '-62.0%',
      original: '',
      compiled: '',
    };

    vi.spyOn(apiClient, 'getHistory').mockResolvedValueOnce(makeHistoryResponse([dryRunRow, localFastRow]));

    render(<HistoryView health={makeHealth()} authRevision={0} />);

    const tsCell = await screen.findByText('12-17 08:02:05');
    expect(tsCell).toHaveAttribute('title', '2026-12-17T08:02:05-08:00');

    const rows = screen.getAllByRole('row').slice(1);
    // Dry-Run label must NOT be duplicated as "[Dry-Run] Dry-Run"
    expect(within(rows[0]).getAllByText('Dry-Run')).toHaveLength(1);
    expect(within(rows[0]).getByText('—')).toBeInTheDocument();

    // local_fast / omitted elapsed_ms row displays "<1 ms"
    expect(within(rows[1]).getByText('<1 ms')).toBeInTheDocument();
  });

  it('redacts nested secrets in stages, block_reasons, reason_detail, and why_adopted on JSON export (SEC-02)', async () => {
    const secretQuery = 'AIzaSySecret1234567890';
    const secretSK = 'sk-proj-secret1234567890abcdef';
    const secretBearer = 'secret-tok-99999999';

    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    const createObjectURL = vi.fn((_blob: Blob) => 'blob:hist-sec02');
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: createObjectURL });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() });

    const secretEntry: AuditHistoryEntry = {
      id: 'h-sec02-1',
      created_at: '2026-12-17T10:16:00Z',
      unix_ts: 1700000200,
      timestamp: '2026-12-17 10:16:00',
      source: 'proxy',
      protocol: 'gemini',
      role: 'user',
      decision: 'kept_original',
      reason_detail: `dropped "https://host/v1?key=${secretQuery}"`,
      why_adopted: [`why ${secretSK}`],
      block_reasons: [
        {
          role: 'user',
          strategy: 'deep',
          reason_code: 'validation_failed_fallback',
          reason_label: `Bearer ${secretBearer}`,
        },
      ],
      stages: [
        {
          name: 'validate',
          label: '校验',
          executed: true,
          status: 'failed',
          duration_ms: 8,
          detail: `detail ${secretSK}`,
          evidence: [`?key=${secretQuery}`],
          attempts: [
            {
              attempt: 1,
              method: 'local_guards',
              status: 'failed',
              detail: `Bearer ${secretBearer}`,
              issues: [`dropped "https://host/v1?key=${secretQuery}"`],
            },
          ],
        },
      ],
      original: 'clean orig',
      compiled: 'clean orig',
    };

    vi.spyOn(apiClient, 'getHistory').mockResolvedValue(makeHistoryResponse([secretEntry], 1, 1));

    render(
      <ToastProvider>
        <HistoryView health={makeHealth()} authRevision={0} />
      </ToastProvider>,
    );
    await screen.findByText('12-17 10:16:00');

    fireEvent.click(screen.getByRole('button', { name: /导出 JSON/ }));
    await waitFor(() => {
      expect(clickSpy).toHaveBeenCalledTimes(1);
    });

    const jsonBlob = createObjectURL.mock.calls[0][0] as Blob;
    const jsonText = await new Promise<string>((resolve) => {
      const reader = new FileReader();
      reader.onload = () => resolve(String(reader.result || ''));
      reader.readAsText(jsonBlob);
    });

    for (const secret of [secretQuery, secretSK, secretBearer]) {
      expect(jsonText).not.toContain(secret);
    }
    const parsed = JSON.parse(jsonText) as { entries: AuditHistoryEntry[] };
    expect(parsed.entries[0].stages?.[0]?.attempts?.[0]?.issues?.[0]).toBe(
      'dropped "https://host/v1?key=***[REDACTED]"',
    );
    expect(parsed.entries[0].block_reasons?.[0]?.reason_label).toBe('Bearer ***[REDACTED]');
  });
});
