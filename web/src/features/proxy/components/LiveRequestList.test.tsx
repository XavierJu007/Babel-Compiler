import { fireEvent, render, screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../../api/client';
import type { ProxyLog, ProxyLogsResponse } from '../../../api/types';
import ShortcutsModal from '../../../components/layout/ShortcutsModal';
import { ToastProvider } from '../../../components/ui/ToastProvider';
import LiveRequestList from './LiveRequestList';

function makeLogsResponse(logs: ProxyLog[]): ProxyLogsResponse {
  return {
    redact_enabled: true,
    circuit: { state: 'CLOSED' },
    concurrency: { limit: 4, in_flight: 0 },
    adaptive_concurrency: {},
    proxy_speed: {} as ProxyLogsResponse['proxy_speed'],
    metrics: {} as ProxyLogsResponse['metrics'],
    roi: {} as ProxyLogsResponse['roi'],
    breakdown: { by_role: {}, by_protocol: {} },
    storage: {
      entries: logs.length,
      max_entries: 500,
      unique_bytes: 0,
      logical_bytes: 0,
      dedup_saved_bytes: 0,
      max_bytes: 1024,
      evicted_bodies: 0,
    },
    setup: {} as ProxyLogsResponse['setup'],
    logs,
    pagination: {
      page: 1,
      page_size: 20,
      total_logs: logs.length,
      filtered_total: logs.length,
      total_pages: 1,
    },
  };
}

describe('LiveRequestList keyboard navigation & ShortcutsModal docs', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('moves row focus with ArrowDown/ArrowUp, opens RequestInspectorDrawer on Enter, and clears selection on Escape', async () => {
    const logs: ProxyLog[] = [
      {
        id: 'live-kb-1',
        timestamp: '2026-12-24 11:00:01',
        protocol: 'anthropic',
        client_name: 'Claude Code',
        dialect: 'babel',
        role: 'system',
        decision: 'adopted',
        ratio: '-35.0%',
        cache_hit: false,
        redacted: false,
        original: 'Original prompt 1',
        compiled: 'Compiled 1',
      },
      {
        id: 'live-kb-2',
        timestamp: '2026-12-24 11:00:02',
        protocol: 'openai',
        client_name: 'Codex CLI',
        dialect: 'babel',
        role: 'user',
        decision: 'local_fast',
        ratio: '-20.0%',
        cache_hit: false,
        redacted: false,
        original: 'Original prompt 2',
        compiled: 'Compiled 2',
      },
      {
        id: 'live-kb-3',
        timestamp: '2026-12-24 11:00:03',
        protocol: 'gemini',
        client_name: 'Gemini CLI',
        dialect: 'babel',
        role: 'system',
        decision: 'kept_original',
        ratio: '0.0%',
        cache_hit: false,
        redacted: false,
        original: 'Original prompt 3',
        compiled: 'Original prompt 3',
      },
    ];

    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse(logs));

    render(
      <ToastProvider>
        <LiveRequestList authRevision={0} />
      </ToastProvider>,
    );

    const row1 = await screen.findByRole('button', { name: /2026-12-24 11:00:01/ });
    const row2 = screen.getByRole('button', { name: /2026-12-24 11:00:02/ });
    const row3 = screen.getByRole('button', { name: /2026-12-24 11:00:03/ });

    row1.focus();
    expect(document.activeElement).toBe(row1);

    fireEvent.keyDown(row1, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(row2);
    expect(row2).toHaveAttribute('data-selected', 'true');

    fireEvent.keyDown(row2, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(row3);
    expect(row3).toHaveAttribute('data-selected', 'true');

    fireEvent.keyDown(row3, { key: 'ArrowUp' });
    expect(document.activeElement).toBe(row2);
    expect(row2).toHaveAttribute('data-selected', 'true');

    // Enter opens RequestInspectorDrawer for focused row2
    fireEvent.keyDown(row2, { key: 'Enter' });
    const drawer = await screen.findByTestId('request-inspector-drawer');
    expect(within(drawer).getByText('live-kb-2')).toBeInTheDocument();

    // Close drawer and press Escape on row2 to clear selection
    fireEvent.click(within(drawer).getByRole('button', { name: '关闭详情抽屉' }));
    fireEvent.keyDown(row2, { key: 'Escape' });
    expect(row2).toHaveAttribute('data-selected', 'false');
  });

  it('documents live-list ArrowUp/ArrowDown/Enter shortcuts in ShortcutsModal', () => {
    render(<ShortcutsModal open onClose={vi.fn()} />);
    const dialog = screen.getByRole('dialog', { name: '快捷键参考' });
    expect(within(dialog).getByText('实时请求与历史列表')).toBeInTheDocument();
    expect(within(dialog).getByText(/在实时请求流与历史审计列表中上下移动行焦点/)).toBeInTheDocument();
    expect(within(dialog).getByText(/打开当前焦点行的请求详情检查器/)).toBeInTheDocument();
    expect(within(dialog).getByText('Enter')).toBeInTheDocument();
  });
});
