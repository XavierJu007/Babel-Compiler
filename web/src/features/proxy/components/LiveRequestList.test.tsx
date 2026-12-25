import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../../api/client';
import type { ProxyLog, ProxyLogsResponse, RequestMetering } from '../../../api/types';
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
});
