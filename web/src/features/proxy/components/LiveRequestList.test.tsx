import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { useState } from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../../api/client';
import type { HealthResponse, ProxyLog, ProxyLogsResponse, RequestMetering } from '../../../api/types';
import ShortcutsModal from '../../../components/layout/ShortcutsModal';
import { ToastProvider } from '../../../components/ui/ToastProvider';
import { LowPowerProvider } from '../../../runtime/LowPowerContext';
import { RuntimeProvider, useRuntime } from '../../../runtime/RuntimeContext';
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
    expect(within(dialog).getByText(/在按请求聚合视图中展开或收起同请求文本块/)).toBeInTheDocument();
  });

  it('groups multi-block requests without double-counting, supports grouped/flat toggle, keyboard expand/collapse, and lazy sibling detail fetch', async () => {
    const sharedMetering: RequestMetering = {
      original_tokens: 4000,
      sent_tokens: 2400,
      saved_tokens: 1600,
      candidate_tokens: 2400,
      compiler_input_tokens: 0,
      compiler_output_tokens: 0,
      validator_input_tokens: 0,
      validator_output_tokens: 0,
      precision: 'exact',
      gross_saved_usd: 0.01,
      compiler_cost_usd: 0,
      validator_cost_usd: 0,
      net_saved_usd: 0.01,
    };

    const logs: ProxyLog[] = [
      {
        id: '1700-12',
        request_id: 'req-live-grp',
        timestamp: '2026-12-24 12:00:05',
        protocol: 'anthropic',
        client_name: 'Claude Code',
        dialect: 'babel',
        role: 'tool_result',
        decision: 'local_fast',
        strategy: 'tool_result_distill',
        ratio: '文本 Token（精确）1000→500 (减少50.0%)',
        cache_hit: false,
        redacted: false,
        elapsed_ms: 8,
        text_omitted: true,
        original: '',
        compiled: '',
        metering: sharedMetering,
      },
      {
        id: '1700-11',
        request_id: 'req-live-grp',
        timestamp: '2026-12-24 12:00:04',
        protocol: 'anthropic',
        client_name: 'Claude Code',
        dialect: 'babel',
        role: 'system',
        decision: 'adopted',
        strategy: 'llm_compile',
        ratio: '文本 Token（精确）3000→1900 (减少36.7%)',
        cache_hit: false,
        redacted: false,
        elapsed_ms: 140,
        text_omitted: false,
        original: 'System prompt original body',
        compiled: 'System prompt compiled',
        metering: sharedMetering,
      },
      {
        id: '1700-10',
        timestamp: '2026-12-24 12:00:01',
        protocol: 'openai',
        client_name: 'Codex CLI',
        dialect: 'babel',
        role: 'user',
        decision: 'kept_original',
        ratio: '0.0%',
        cache_hit: false,
        redacted: false,
        elapsed_ms: 15,
        original: 'Standalone legacy prompt',
        compiled: 'Standalone legacy prompt',
      },
    ];

    vi.spyOn(apiClient, 'getLogs').mockResolvedValue(makeLogsResponse(logs));
    const detailSpy = vi.spyOn(apiClient, 'getLogDetail').mockResolvedValue({
      log: {
        ...logs[0],
        text_omitted: false,
        original: 'Fetched lazy tool_result original body',
        compiled: 'Fetched lazy tool_result compiled body',
      },
    });

    render(
      <ToastProvider>
        <LiveRequestList authRevision={0} />
      </ToastProvider>,
    );

    // Default grouped mode renders 1 grouped row (2 块) + 1 standalone row
    const groupRow = await screen.findByTestId('live-request-group');
    expect(groupRow).toHaveAttribute('data-request-id', 'req-live-grp');
    // Honest request-level total (4,000 -> 2,400, -40.0%, max 140 ms), NEVER double-counted 8,000!
    expect(groupRow).toHaveTextContent('2 块');
    expect(groupRow).toHaveTextContent('4,000 → 2,400');
    expect(groupRow).toHaveTextContent('-40.0%');
    expect(groupRow).toHaveTextContent('140 ms');

    // Keyboard ArrowRight on group inspect button expands inline child sub-rows
    const groupButtons = within(groupRow).getAllByRole('button');
    expect(groupButtons).toHaveLength(2);
    const chevronBtn = groupButtons[0];
    const mainInspectBtn = groupButtons[1];
    expect(chevronBtn).toHaveAttribute('aria-expanded', 'false');

    mainInspectBtn.focus();
    fireEvent.keyDown(mainInspectBtn, { key: 'ArrowRight' });
    expect(chevronBtn).toHaveAttribute('aria-expanded', 'true');

    // Expanded child sub-rows show per-block deltas (NOT full-request 4,000 -> 2,400!)
    const childRows = screen.getAllByRole('button', { name: /system|tool_result/ });
    const childSystem = childRows.find((el) => el.getAttribute('data-group-child') === 'req:req-live-grp' && el.textContent?.includes('system'))!;
    const childTool = childRows.find((el) => el.getAttribute('data-group-child') === 'req:req-live-grp' && el.textContent?.includes('tool_result'))!;
    expect(childSystem).toHaveTextContent('3,000 → 1,900');
    expect(childTool).toHaveTextContent('1,000 → 500');
    expect(childTool).not.toHaveTextContent('4,000 → 2,400');

    // ArrowLeft on child returns focus to parent group row, second ArrowLeft collapses
    childSystem.focus();
    fireEvent.keyDown(childSystem, { key: 'ArrowLeft' });
    expect(document.activeElement).toBe(mainInspectBtn);
    fireEvent.keyDown(mainInspectBtn, { key: 'ArrowLeft' });
    expect(chevronBtn).toHaveAttribute('aria-expanded', 'false');

    // Enter opens RequestInspectorDrawer with sibling switcher, clicking text_omitted sibling triggers lazy getLogDetail
    fireEvent.keyDown(mainInspectBtn, { key: 'Enter' });
    const drawer = await screen.findByTestId('request-inspector-drawer');
    const switcher = within(drawer).getByTestId('inspector-sibling-switcher');
    fireEvent.click(within(switcher).getByRole('button', { name: /tool_result/ }));

    await waitFor(() => {
      expect(detailSpy).toHaveBeenCalledWith('1700-12', expect.any(AbortSignal));
      expect(drawer).toHaveTextContent('Fetched lazy tool_result original body');
    });

    // Switch to flat view ("按块展开") renders all 3 rows flat without groups
    fireEvent.click(within(drawer).getByRole('button', { name: '关闭详情抽屉' }));
    fireEvent.click(screen.getByRole('button', { name: '按块展开' }));
    expect(screen.queryByTestId('live-request-group')).not.toBeInTheDocument();
  });

  it('renders cached Page 1 rows on Page 1 -> Page 2 -> Page 1 (304 stale snapshot_seq) and tab-return mount without downgrading global runtime snapshot_seq', async () => {
    const baseHealth: HealthResponse = {
      status: 'ok',
      version: 'v2.4.0',
      instance_id: 'inst-w64',
      snapshot_seq: 40,
      server_time_unix: 1700000100,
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

    const makePagedSnapshot = (
      page: number,
      snapshotSeq: number,
      clientName: string,
      instanceId = 'inst-w64',
    ): ProxyLogsResponse => ({
      ...makeLogsResponse([
        {
          id: `log-p${page}-seq${snapshotSeq}`,
          timestamp: `2026-12-24 23:47:0${page}`,
          protocol: 'anthropic',
          client_name: clientName,
          dialect: 'babel',
          role: 'system',
          decision: 'adopted',
          ratio: '-28.0%',
          cache_hit: false,
          redacted: false,
          original: `Original page ${page}`,
          compiled: `Compiled page ${page}`,
        },
      ]),
      instance_id: instanceId,
      snapshot_seq: snapshotSeq,
      server_time_unix: 1700000100,
      pagination: {
        page,
        page_size: 20,
        total_logs: 40,
        filtered_total: 40,
        total_pages: 2,
      },
    });

    const page1Cached = makePagedSnapshot(1, 41, 'Page 1 Alpha Client');
    const page2Fresh = makePagedSnapshot(2, 42, 'Page 2 Beta Client');

    vi.spyOn(apiClient, 'healthz').mockResolvedValue({
      ...baseHealth,
      snapshot_seq: 45,
      server_time_unix: 1700000120,
    });
    vi.spyOn(apiClient, 'getLogs').mockImplementation(async (params) => {
      if (params?.page === 2) {
        return page2Fresh;
      }
      // Simulates HTTP 304 Not Modified returning cached Page 1 JSON with snapshot_seq=41
      return page1Cached;
    });

    const syncOutcomes: boolean[] = [];

    function Harness() {
      const runtime = useRuntime();
      const [mounted, setMounted] = useState(true);
      return (
        <div>
          <span data-testid="runtime-seq">{runtime.health?.snapshot_seq ?? 'none'}</span>
          <button type="button" onClick={() => setMounted((v) => !v)}>
            toggle-tab
          </button>
          <button type="button" onClick={() => void runtime.refreshHealth()}>
            poll-healthz
          </button>
          {mounted && (
            <LiveRequestList
              authRevision={0}
              onSnapshot={(snap, startedAt) => {
                const accepted = runtime.syncFromLogsSnapshot(snap, startedAt);
                syncOutcomes.push(accepted);
                return accepted;
              }}
            />
          )}
        </div>
      );
    }

    render(
      <LowPowerProvider>
        <RuntimeProvider initialHealth={baseHealth} disableAutoPolling>
          <ToastProvider>
            <Harness />
          </ToastProvider>
        </RuntimeProvider>
      </LowPowerProvider>,
    );

    // 1. Page 1 loads with snapshot_seq=41 (> 40)
    await waitFor(() => {
      expect(screen.getByText('Page 1 Alpha Client')).toBeInTheDocument();
      expect(screen.getByTestId('runtime-seq')).toHaveTextContent('41');
    });
    expect(syncOutcomes).toEqual([true]);

    // 2. Navigate to Page 2 (snapshot_seq=42 advances RuntimeContext cursor to 42)
    fireEvent.click(screen.getByRole('button', { name: '下一页' }));
    await waitFor(() => {
      expect(screen.getByText('Page 2 Beta Client')).toBeInTheDocument();
      expect(screen.getByTestId('runtime-seq')).toHaveTextContent('42');
    });
    expect(syncOutcomes).toEqual([true, true]);

    // 3. Navigate back to Page 1 -> 304 returns cached snapshot_seq=41 (< 42).
    // syncFromLogsSnapshot returns false (global seq stays 42), yet Page 1 rows render immediately!
    fireEvent.click(screen.getByRole('button', { name: '上一页' }));
    await waitFor(() => {
      expect(screen.getByText('Page 1 Alpha Client')).toBeInTheDocument();
      expect(screen.queryByText('Page 2 Beta Client')).not.toBeInTheDocument();
    });
    expect(screen.getByTestId('runtime-seq')).toHaveTextContent('42');
    expect(syncOutcomes).toEqual([true, true, false]);

    // 4. Tab-return: unmount LiveRequestList, advance /healthz to snapshot_seq=45, remount LiveRequestList.
    // Cached Page 1 (snapshot_seq=41 < 45) still renders immediately instead of showing empty state!
    fireEvent.click(screen.getByRole('button', { name: 'toggle-tab' }));
    expect(screen.queryByTestId('live-request-stream')).not.toBeInTheDocument();

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'poll-healthz' }));
      await Promise.resolve();
    });
    await waitFor(() => {
      expect(screen.getByTestId('runtime-seq')).toHaveTextContent('45');
    });

    fireEvent.click(screen.getByRole('button', { name: 'toggle-tab' }));
    await waitFor(() => {
      expect(screen.getByText('Page 1 Alpha Client')).toBeInTheDocument();
    });
    expect(screen.queryByText('暂无符合条件的代理请求')).not.toBeInTheDocument();
    expect(screen.getByTestId('runtime-seq')).toHaveTextContent('45');
    expect(syncOutcomes).toEqual([true, true, false, false]);
  });
});
