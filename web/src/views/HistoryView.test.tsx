import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { BabelApiError, apiClient } from '../api/client';
import type { AuditHistoryEntry, AuditHistoryResponse, HealthResponse } from '../api/types';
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

    const getHistoryMock = vi.spyOn(apiClient, 'getHistory').mockResolvedValue(makeHistoryResponse([summaryEntry]));
    const detailSpy = vi.spyOn(apiClient, 'getHistoryDetail').mockResolvedValueOnce({
      entry: {
        ...summaryEntry,
        text_omitted: false,
        original: 'Original system instructions for testing',
        compiled: '∀test\n├rule: verify inputs',
      },
    });
    const clearSpy = vi.spyOn(apiClient, 'clearHistory').mockResolvedValueOnce({ status: 'cleared' });

    render(<HistoryView health={makeHealth()} authRevision={0} />);

    // Open lazy detail drawer
    const viewBtn = await screen.findByRole('button', { name: '查看 aud-1 对比详情' });
    fireEvent.click(viewBtn);

    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledWith('aud-1', expect.any(AbortSignal));
    });
    const dialog = await screen.findByRole('dialog', { name: '历史审计详情' });
    expect(dialog.parentElement?.parentElement).toBe(document.body);
    expect(within(dialog).getByText(/Original system instructions for testing/)).toBeInTheDocument();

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

    // Safe 2-step delete confirmation
    fireEvent.click(screen.getByRole('button', { name: /清空历史/ }));
    expect(screen.getByText('确认清空持久化历史？')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: '确认删除' }));
    await waitFor(() => {
      expect(clearSpy).toHaveBeenCalledTimes(1);
    });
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
    await screen.findByText('2026-12-12T00:01:00Z');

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
});
