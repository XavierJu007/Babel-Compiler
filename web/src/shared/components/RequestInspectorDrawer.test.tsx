import { fireEvent, render, screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { ProxyLog } from '../../api/types';
import { ToastProvider } from '../../components/ui/ToastProvider';
import { DraftsProvider, useDrafts } from '../../runtime/DraftsContext';
import RequestInspectorDrawer from './RequestInspectorDrawer';

function CompilerInputProbe() {
  const { compiler } = useDrafts();
  return <div data-testid="compiler-draft-input">{compiler.rawInput}</div>;
}

describe('RequestInspectorDrawer H1 Waterfall, Token-Role Delta Bar & Simulator Handoff', () => {
  beforeEach(() => {
    sessionStorage.clear();
    vi.restoreAllMocks();
  });

  it('renders proportional waterfall timeline with explicit start_offset_ms and sequential legacy fallback without fabricating unexecuted ms', () => {
    const record: ProxyLog = {
      id: 'wf-1',
      timestamp: '2026-12-24 10:00:00',
      protocol: 'anthropic',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '-38.0%',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 200,
      original: 'Long system prompt text for waterfall testing',
      compiled: 'Compact prompt',
      stages: [
        {
          name: 'extract',
          label: '提取文本块',
          executed: true,
          status: 'passed',
          start_offset_ms: 0,
          duration_ms: 0.5,
          method: 'anthropic_adapter',
        },
        {
          name: 'local_compress',
          label: '本地确定性压缩',
          executed: true,
          status: 'passed',
          start_offset_ms: 1,
          duration_ms: 2,
          method: 'local_fast',
        },
        {
          name: 'llm_compile',
          label: '语义模型编译',
          executed: true,
          status: 'passed',
          start_offset_ms: 10,
          duration_ms: 90,
          method: 'llm_compile',
        },
        {
          name: 'validate_semantic',
          label: 'LLM 语义审计',
          executed: false,
          status: 'not_applicable',
          duration_ms: 0,
        },
        {
          name: 'upstream',
          label: '上游请求完成 (HTTP 200)',
          executed: true,
          status: 'passed',
          // Omit start_offset_ms on purpose to verify sequential cursor fallback (10 + 90 = 100ms)
          duration_ms: 100,
        },
      ],
    };

    render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={record} onClose={vi.fn()} />
      </ToastProvider>,
    );

    const checklist = screen.getByTestId('inspector-stage-checklist');
    expect(within(checklist).getByTestId('waterfall-axis-total')).toHaveTextContent('0 ms — 200 ms');

    const localRow = checklist.querySelector('[data-stage-name="local_compress"]') as HTMLElement;
    const localBar = within(localRow).getByTestId('waterfall-bar');
    expect(localBar).toHaveAttribute('data-stage-category', 'local_fast');
    expect(localBar).toHaveAttribute('data-start-ms', '1.00');
    expect(localBar.style.left).toBe('0.5%');

    const llmRow = checklist.querySelector('[data-stage-name="llm_compile"]') as HTMLElement;
    const llmBar = within(llmRow).getByTestId('waterfall-bar');
    expect(llmBar).toHaveAttribute('data-stage-category', 'llm_compile');
    expect(llmBar.style.left).toBe('5%');
    expect(llmBar.style.width).toBe('45%');

    // Legacy stage without start_offset_ms stacks sequentially after cursor (100ms -> 50%)
    const upstreamRow = checklist.querySelector('[data-stage-name="upstream"]') as HTMLElement;
    const upstreamBar = within(upstreamRow).getByTestId('waterfall-bar');
    expect(upstreamBar).toHaveAttribute('data-stage-category', 'upstream');
    expect(upstreamBar).toHaveAttribute('data-start-ms', '100.00');
    expect(upstreamBar.style.left).toBe('50%');
    expect(upstreamBar.style.width).toBe('50%');

    // Unexecuted stage renders NO fabricated bar and keeps "—" duration
    const unexecutedRow = checklist.querySelector('[data-stage-name="validate_semantic"]') as HTMLElement;
    expect(within(unexecutedRow).queryByTestId('waterfall-bar')).not.toBeInTheDocument();
    expect(unexecutedRow).toHaveTextContent('不适用');
    expect(unexecutedRow).toHaveTextContent('—');
  });

  it('renders stacked Token-Role Delta Bar grouping system, tools, tool_result, history, and user when token counts exist', () => {
    const record: ProxyLog = {
      id: 'role-delta-1',
      timestamp: '2026-12-24 10:05:00',
      protocol: 'openai',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '-40.0%',
      cache_hit: false,
      redacted: false,
      original: 'Prompt text',
      compiled: 'Short',
      block_reasons: [
        { role: 'system', strategy: 'llm_compile', reason_code: 'adopted', reason_label: '系统提示压缩', orig_tokens: 1200, saved_tokens: 500 },
        { role: 'developer', strategy: 'local_fast', reason_code: 'adopted_local', reason_label: '开发者指令压缩', orig_tokens: 300, saved_tokens: 100 },
        { role: 'tools', strategy: 'local_tool_schema', reason_code: 'adopted_local', reason_label: '工具 Schema 瘦身', orig_tokens: 2000, saved_tokens: 900 },
        { role: 'tool_result', strategy: 'tool_result_distill', reason_code: 'adopted_local', reason_label: '工具结果蒸馏', orig_tokens: 1500, saved_tokens: 800 },
        { role: 'history', strategy: 'local_fast', reason_code: 'adopted_local', reason_label: '历史消息压实', orig_tokens: 600, saved_tokens: 200 },
        { role: 'user', strategy: 'passthrough', reason_code: 'too_short', reason_label: '短文本透传', orig_tokens: 400, saved_tokens: 0 },
      ],
    };

    render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={record} onClose={vi.fn()} />
      </ToastProvider>,
    );

    const deltaBar = screen.getByTestId('inspector-role-delta-bar');
    expect(deltaBar).toHaveTextContent('原 6,000 tok → 省 2,500 tok');

    expect(within(deltaBar).getByTestId('role-delta-segment-system')).toBeInTheDocument();
    expect(within(deltaBar).getByTestId('role-delta-segment-tools')).toBeInTheDocument();
    expect(within(deltaBar).getByTestId('role-delta-segment-tool_result')).toBeInTheDocument();
    expect(within(deltaBar).getByTestId('role-delta-segment-history')).toBeInTheDocument();
    expect(within(deltaBar).getByTestId('role-delta-segment-user')).toBeInTheDocument();

    // system + developer aggregated cleanly into system (1,500 -> 600 saved)
    const items = within(deltaBar).getAllByTestId('role-delta-item');
    expect(items).toHaveLength(5);
    expect(items[0]).toHaveAttribute('data-role', 'system');
    expect(items[0]).toHaveTextContent('1,500 → 省 600 tok (-40.0%)');
    expect(items[1]).toHaveAttribute('data-role', 'tools');
    expect(items[1]).toHaveTextContent('2,000 → 省 900 tok (-45.0%)');
    expect(items[2]).toHaveAttribute('data-role', 'tool_result');
    expect(items[2]).toHaveTextContent('1,500 → 省 800 tok (-53.3%)');
  });

  it('hands off non-empty record.original to compiler simulator, sets sessionStorage flag, closes drawer, and dispatches babel:navigate-tab', () => {
    const onClose = vi.fn();
    const navEvents: unknown[] = [];
    const onNav = (ev: Event) => navEvents.push((ev as CustomEvent).detail);
    window.addEventListener('babel:navigate-tab', onNav);

    const record: ProxyLog = {
      id: 'sim-1',
      timestamp: '2026-12-24 10:10:00',
      protocol: 'anthropic',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '-30.0%',
      cache_hit: false,
      redacted: false,
      original: 'You are an expert software architect. Preserve every constraint strictly.',
      compiled: '∀role:arch;keep_constraints',
    };

    const { rerender } = render(
      <DraftsProvider>
        <ToastProvider>
          <CompilerInputProbe />
          <RequestInspectorDrawer open loading={false} error={null} record={record} onClose={onClose} />
        </ToastProvider>
      </DraftsProvider>,
    );

    const simBtn = screen.getByRole('button', { name: '在编译台模拟策略' });
    fireEvent.click(simBtn);

    expect(sessionStorage.getItem('babel:compiler_open_compare')).toBe('1');
    expect(screen.getByTestId('compiler-draft-input')).toHaveTextContent(record.original);
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(navEvents).toEqual(['compiler']);

    // Empty record.original hides the simulator button
    rerender(
      <DraftsProvider>
        <ToastProvider>
          <CompilerInputProbe />
          <RequestInspectorDrawer
            open
            loading={false}
            error={null}
            record={{ ...record, id: 'sim-empty', original: '' }}
            onClose={onClose}
          />
        </ToastProvider>
      </DraftsProvider>,
    );
    expect(screen.queryByRole('button', { name: '在编译台模拟策略' })).not.toBeInTheDocument();

    window.removeEventListener('babel:navigate-tab', onNav);
  });

  it('aggregates tool:<name> definitions into the tools bucket while keeping tool_result in tool_result (P1-10)', () => {
    const record: ProxyLog = {
      id: 'role-tool-def-1',
      timestamp: '2026-12-24 10:15:00',
      protocol: 'anthropic',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '-25.0%',
      cache_hit: false,
      redacted: false,
      original: 'Prompt text',
      compiled: 'Short',
      block_reasons: [
        { role: 'tool:read_file', strategy: 'local_tool_schema', reason_code: 'adopted_local', reason_label: '工具定义压缩', orig_tokens: 800, saved_tokens: 200 },
        { role: 'tool:get_tool_result', strategy: 'local_tool_schema', reason_code: 'adopted_local', reason_label: '工具定义压缩', orig_tokens: 400, saved_tokens: 100 },
        { role: 'tool_result', strategy: 'tool_result_distill', reason_code: 'adopted_local', reason_label: '工具输出蒸馏', orig_tokens: 1000, saved_tokens: 500 },
        { role: 'tool', strategy: 'local_tool_result', reason_code: 'adopted_local', reason_label: '工具输出压实', orig_tokens: 200, saved_tokens: 50 },
      ],
    };

    render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={record} onClose={vi.fn()} />
      </ToastProvider>,
    );

    const deltaBar = screen.getByTestId('inspector-role-delta-bar');
    const items = within(deltaBar).getAllByTestId('role-delta-item');
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveAttribute('data-role', 'tools');
    expect(items[0]).toHaveTextContent('1,200 → 省 300 tok (-25.0%)');
    expect(items[1]).toHaveAttribute('data-role', 'tool_result');
    expect(items[1]).toHaveTextContent('1,200 → 省 550 tok (-45.8%)');
  });

  it('collapses >6 all-passed validation attempts into a compact summary while expanding <=6 or failed/repaired trails', () => {
    const passed16 = Array.from({ length: 16 }, (_, idx) => ({
      attempt: idx + 1,
      method: 'local_guards',
      status: 'passed' as const,
      duration_ms: 0.02,
    }));

    const baseRecord: ProxyLog = {
      id: 'wf-attempts-1',
      timestamp: '2026-12-24 10:20:00',
      protocol: 'openai',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '-13.7%',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 48,
      original: 'Prompt text',
      compiled: 'Short',
      stages: [
        {
          name: 'validate',
          label: '结构与语义校验',
          executed: true,
          status: 'passed',
          duration_ms: 0.36,
          method: 'local_guards',
          final_disposition: 'adopted',
          attempts: passed16,
        },
      ],
    };

    const { rerender } = render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={baseRecord} onClose={vi.fn()} />
      </ToastProvider>,
    );

    const trail16 = screen.getByTestId('stage-attempt-trail');
    expect(trail16).toHaveTextContent('共 16 次校验全部通过（#1–#16）');
    expect(trail16).not.toHaveTextContent('尝试 #1 通过');

    // <= 6 all-passed attempts remain individually listed
    rerender(
      <ToastProvider>
        <RequestInspectorDrawer
          open
          loading={false}
          error={null}
          record={{
            ...baseRecord,
            id: 'wf-attempts-6',
            stages: [{ ...baseRecord.stages![0], attempts: passed16.slice(0, 6) }],
          }}
          onClose={vi.fn()}
        />
      </ToastProvider>,
    );
    const trail6 = screen.getByTestId('stage-attempt-trail');
    expect(trail6).toHaveTextContent('尝试 #1 通过 → 尝试 #2 通过 → 尝试 #3 通过 → 尝试 #4 通过 → 尝试 #5 通过 → 尝试 #6 通过');

    // > 6 attempts with a failed/repaired attempt ALWAYS render every step individually
    const mixedAttempts = [
      ...passed16.slice(0, 5),
      { attempt: 6, method: 'local_guards', status: 'failed' as const, duration_ms: 0.1 },
      { attempt: 6, method: 'literal_repair', status: 'repaired' as const, duration_ms: 0.1 },
      { attempt: 7, method: 'local_guards', status: 'passed' as const, duration_ms: 0.1 },
    ];
    rerender(
      <ToastProvider>
        <RequestInspectorDrawer
          open
          loading={false}
          error={null}
          record={{
            ...baseRecord,
            id: 'wf-attempts-mixed',
            stages: [{ ...baseRecord.stages![0], attempts: mixedAttempts }],
          }}
          onClose={vi.fn()}
        />
      </ToastProvider>,
    );
    const trailMixed = screen.getByTestId('stage-attempt-trail');
    expect(trailMixed).toHaveTextContent('尝试 #6 未通过 → 自动字面量修复 → 尝试 #7 通过');
    expect(trailMixed).not.toHaveTextContent('全部通过');
  });
});
