import { fireEvent, render, screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { ProxyLog } from '../../api/types';
import { ToastProvider } from '../../components/ui/ToastProvider';
import { DraftsProvider, useDrafts } from '../../runtime/DraftsContext';
import RequestInspectorDrawer, {
  formatGuardAlertLabel,
  formatTierRoutedLabel,
} from './RequestInspectorDrawer';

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

  it('supports uncontrolled sibling-block switching with disambiguated labels, keyboard cycling, Waterfall/Role-Delta stability, and active-sibling compiler handoff', () => {
    const onClose = vi.fn();
    const sharedStages = [
      {
        name: 'extract',
        label: '提取文本块',
        executed: true,
        status: 'passed',
        start_offset_ms: 0,
        duration_ms: 1,
      },
      {
        name: 'upstream',
        label: '上游请求完成 (HTTP 200)',
        executed: true,
        status: 'passed',
        start_offset_ms: 10,
        duration_ms: 90,
      },
    ];
    const sharedReasons = [
      { role: 'system', strategy: 'llm_compile', reason_code: 'adopted', reason_label: '已采用', orig_tokens: 1000, saved_tokens: 400 },
      { role: 'tool_result', strategy: 'tool_result_distill', reason_code: 'adopted_local', reason_label: '蒸馏', orig_tokens: 800, saved_tokens: 400 },
    ];
    const sibSystem: ProxyLog = {
      id: 'sib-1',
      request_id: 'req-w63',
      timestamp: '2026-12-24 11:00:00',
      protocol: 'anthropic',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '文本 Token（估算）1000→600 (减少40.0%)',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 100,
      original: 'SYSTEM_ORIGINAL_PAYLOAD_ALPHA',
      compiled: 'SYSTEM_COMPILED_ALPHA',
      stages: sharedStages,
      block_reasons: sharedReasons,
    };
    const sibTool1: ProxyLog = {
      id: 'sib-2',
      request_id: 'req-w63',
      timestamp: '2026-12-24 11:00:00',
      protocol: 'anthropic',
      dialect: 'babel',
      role: 'tool_result',
      decision: 'local_fast',
      ratio: '文本 Token（估算）500→250 (减少50.0%)',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 5,
      original: 'TOOL_RESULT_ONE_ORIGINAL_BETA',
      compiled: 'TOOL_RESULT_ONE_COMPILED',
    };
    const sibTool2: ProxyLog = {
      id: 'sib-3',
      request_id: 'req-w63',
      timestamp: '2026-12-24 11:00:00',
      protocol: 'anthropic',
      dialect: 'babel',
      role: 'tool_result',
      decision: 'kept_original',
      ratio: '0.0%',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 2,
      original: 'TOOL_RESULT_TWO_ORIGINAL_GAMMA',
      compiled: 'TOOL_RESULT_TWO_ORIGINAL_GAMMA',
    };

    render(
      <DraftsProvider>
        <ToastProvider>
          <CompilerInputProbe />
          <RequestInspectorDrawer
            open
            loading={false}
            error={null}
            record={sibSystem}
            siblingRecords={[sibSystem, sibTool1, sibTool2]}
            onClose={onClose}
          />
        </ToastProvider>
      </DraftsProvider>,
    );

    const switcher = screen.getByTestId('inspector-sibling-switcher');
    const group = within(switcher).getByRole('group', { name: '切换同请求文本块' });
    const btns = within(group).getAllByRole('button');
    expect(btns).toHaveLength(3);
    expect(btns[0]).toHaveAttribute('aria-pressed', 'true');
    expect(btns[0]).toHaveTextContent('system');
    expect(btns[0]).toHaveTextContent('-40.0%');
    expect(btns[1]).toHaveTextContent('tool_result #1');
    expect(btns[1]).toHaveTextContent('-50.0%');
    expect(btns[2]).toHaveTextContent('tool_result #2');

    // Keyboard ArrowRight switches active sibling to tool_result #1
    btns[0].focus();
    fireEvent.keyDown(btns[0], { key: 'ArrowRight' });
    expect(btns[1]).toHaveAttribute('aria-pressed', 'true');
    expect(document.activeElement).toBe(btns[1]);

    // Waterfall & Token-Role Delta Bar remain rock-solid even though sibTool1 omitted stages/block_reasons
    expect(screen.getByTestId('inspector-stage-checklist')).toBeInTheDocument();
    expect(screen.getByTestId('inspector-role-delta-bar')).toBeInTheDocument();

    // Compiler handoff forwards the ACTIVE sibling's original text!
    fireEvent.click(screen.getByRole('button', { name: '在编译台模拟策略' }));
    expect(screen.getByTestId('compiler-draft-input')).toHaveTextContent('TOOL_RESULT_ONE_ORIGINAL_BETA');
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('renders diff-only skeleton during controlled siblingLoading while preserving Hero, Waterfall, Role Delta, and Switcher', () => {
    const onSelectSibling = vi.fn();
    const onRetrySibling = vi.fn();
    const sib1: ProxyLog = {
      id: 'ctrl-1',
      request_id: 'req-ctrl',
      timestamp: '2026-12-24 11:05:00',
      protocol: 'openai',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '-30.0%',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 80,
      original: 'Orig 1',
      compiled: 'Comp 1',
      stages: [{ name: 'upstream', label: '上游请求', executed: true, status: 'passed', duration_ms: 80 }],
      block_reasons: [{ role: 'system', strategy: 'llm', reason_code: 'adopted', reason_label: '已采用', orig_tokens: 1000, saved_tokens: 300 }],
    };
    const sib2: ProxyLog = {
      ...sib1,
      id: 'ctrl-2',
      role: 'user',
      original: '',
      compiled: '',
      text_omitted: true,
    };

    const { rerender } = render(
      <ToastProvider>
        <RequestInspectorDrawer
          open
          loading={false}
          error={null}
          record={sib2}
          siblingRecords={[sib1, sib2]}
          activeSiblingId="ctrl-2"
          siblingLoading
          onSelectSibling={onSelectSibling}
          onRetrySibling={onRetrySibling}
          onClose={vi.fn()}
        />
      </ToastProvider>,
    );

    // Hero, Waterfall, Role Delta, and Switcher stay visible; only diff body shows skeleton
    expect(screen.getByTestId('inspector-live-hero')).toBeInTheDocument();
    expect(screen.getByTestId('inspector-stage-checklist')).toBeInTheDocument();
    expect(screen.getByTestId('inspector-role-delta-bar')).toBeInTheDocument();
    expect(screen.getByTestId('inspector-sibling-switcher')).toBeInTheDocument();
    expect(screen.getByTestId('inspector-sibling-loading')).toBeInTheDocument();

    // Clicking first sibling triggers controlled callback
    const btn1 = screen.getByRole('button', { name: /system/ });
    fireEvent.click(btn1);
    expect(onSelectSibling).toHaveBeenCalledWith(sib1);

    // Sibling error shows inline retry button inside #panel-diff
    rerender(
      <ToastProvider>
        <RequestInspectorDrawer
          open
          loading={false}
          error={null}
          record={sib2}
          siblingRecords={[sib1, sib2]}
          activeSiblingId="ctrl-2"
          siblingLoading={false}
          siblingError="加载块正文失败"
          onSelectSibling={onSelectSibling}
          onRetrySibling={onRetrySibling}
          onClose={vi.fn()}
        />
      </ToastProvider>,
    );
    const errBox = screen.getByTestId('inspector-sibling-error');
    expect(errBox).toHaveTextContent('加载块正文失败');
    fireEvent.click(within(errBox).getByRole('button', { name: '重试' }));
    expect(onRetrySibling).toHaveBeenCalledTimes(1);
  });

  it('displays upstream_route and amber upstream_failovers tag in the metadata header when present', () => {
    const record: ProxyLog = {
      id: 'route-log-1',
      timestamp: '2026-12-25 11:00:00',
      protocol: 'anthropic',
      upstream_model: 'claude-sonnet-4',
      upstream_route: 'Claude-Primary-Relay',
      upstream_failovers: 2,
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '-32.0%',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 210,
      original: 'System prompt payload',
      compiled: 'Compact prompt',
    };

    const { rerender } = render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={record} onClose={vi.fn()} />
      </ToastProvider>,
    );

    const routeTag = screen.getByTestId('inspector-upstream-route');
    expect(routeTag).toHaveTextContent('路由 Claude-Primary-Relay');
    expect(routeTag.className).toContain('min-w-0');
    expect(routeTag.className).toContain('break-all');

    const failoverTag = screen.getByTestId('inspector-upstream-failovers');
    expect(failoverTag).toHaveTextContent('故障切换 ×2');
    expect(failoverTag.className).toContain('text-[var(--status-warn)]');

    // When upstream_failovers is 0 or omitted, failover tag must NOT render
    rerender(
      <ToastProvider>
        <RequestInspectorDrawer
          open
          loading={false}
          error={null}
          record={{ ...record, id: 'route-log-2', upstream_failovers: 0 }}
          onClose={vi.fn()}
        />
      </ToastProvider>,
    );
    expect(screen.getByTestId('inspector-upstream-route')).toHaveTextContent('路由 Claude-Primary-Relay');
    expect(screen.queryByTestId('inspector-upstream-failovers')).not.toBeInTheDocument();
  });

  it('renders translated_protocol, tier_routed, and amber guard_alert tags in header and includes them in copied diagnostics', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    });

    const record: ProxyLog = {
      id: 'v40-log-1',
      timestamp: '2026-12-25 13:15:00',
      protocol: 'anthropic',
      upstream_model: 'gpt-4o-mini',
      translated_protocol: 'anthropic->openai',
      tier_routed: 'gpt-4o-mini',
      guard_alert: 'loop_detected',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '-30.0%',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 140,
      original: 'System prompt payload',
      compiled: 'Compact prompt',
    };

    const { rerender } = render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={record} onClose={vi.fn()} />
      </ToastProvider>,
    );

    const translatedTag = screen.getByTestId('inspector-translated-protocol');
    expect(translatedTag).toHaveTextContent('跨协议 anthropic→openai');
    expect(translatedTag.className).toContain('rounded-[4px]');
    expect(translatedTag.className).not.toContain('rounded-full');

    const tierTag = screen.getByTestId('inspector-tier-routed');
    expect(tierTag).toHaveTextContent('快模型分流 · gpt-4o-mini');
    expect(tierTag.className).toContain('rounded-[4px]');

    const guardTag = screen.getByTestId('inspector-guard-alert');
    expect(guardTag).toHaveTextContent('护栏告警');
    expect(guardTag).toHaveTextContent('loop_detected');
    expect(guardTag.className).toContain('text-[var(--status-warn)]');
    expect(guardTag.className).toContain('rounded-[4px]');

    // Copied diagnostics JSON includes v4.0 metadata fields
    fireEvent.click(screen.getByRole('button', { name: '复制脱敏诊断' }));
    await vi.waitFor(() => {
      expect(writeText).toHaveBeenCalledTimes(1);
    });
    const copiedJson = JSON.parse(String(writeText.mock.calls[0][0]));
    expect(copiedJson.translated_protocol).toBe('anthropic->openai');
    expect(copiedJson.tier_routed).toBe('gpt-4o-mini');
    expect(copiedJson.guard_alert).toBe('loop_detected');

    // Simple fast tier label without model name and absent fields hide tags cleanly
    rerender(
      <ToastProvider>
        <RequestInspectorDrawer
          open
          loading={false}
          error={null}
          record={{
            ...record,
            id: 'v40-log-2',
            translated_protocol: '',
            tier_routed: 'fast',
            guard_alert: '',
          }}
          onClose={vi.fn()}
        />
      </ToastProvider>,
    );
    expect(screen.queryByTestId('inspector-translated-protocol')).not.toBeInTheDocument();
    expect(screen.getByTestId('inspector-tier-routed')).toHaveTextContent('快模型分流');
    expect(screen.queryByTestId('inspector-guard-alert')).not.toBeInTheDocument();
  });

  it('localizes prefixed backend guard_alert strings and formats tier_routed arrows consistently', () => {
    expect(formatGuardAlertLabel('')).toBe('');
    expect(formatGuardAlertLabel('loop_detected')).toBe('护栏告警 · 死循环 (loop_detected)');
    expect(formatGuardAlertLabel('loop_detected (warn, 2x)')).toBe('护栏告警 · 死循环 (warn, 2x)');
    expect(formatGuardAlertLabel('hourly_budget (warn, $5.1200/$5.0000)')).toBe(
      '护栏告警 · 小时预算 (warn, $5.1200/$5.0000)',
    );
    expect(formatGuardAlertLabel('hourly_budget (blocked, $5.1000/$5.0000)')).toBe(
      '护栏告警 · 小时预算 (blocked, $5.1000/$5.0000)',
    );
    expect(formatGuardAlertLabel('daily_budget (warn, $20.0000/$15.0000)')).toBe(
      '护栏告警 · 日预算 (warn, $20.0000/$15.0000)',
    );
    expect(formatGuardAlertLabel('custom_guard_rule')).toBe('护栏告警 · custom_guard_rule');

    expect(formatTierRoutedLabel('')).toBe('');
    expect(formatTierRoutedLabel('fast')).toBe('快模型分流');
    expect(formatTierRoutedLabel('gpt-4o-mini')).toBe('快模型分流 · gpt-4o-mini');
    expect(formatTierRoutedLabel('gpt-4o->gpt-4o-mini')).toBe('快模型分流 · gpt-4o → gpt-4o-mini');
    expect(formatTierRoutedLabel('claude-opus-4 -> claude-haiku-4-5')).toBe(
      '快模型分流 · claude-opus-4 → claude-haiku-4-5',
    );

    const record: ProxyLog = {
      id: 'v40-log-prefixed-1',
      timestamp: '2026-12-25 13:45:00',
      protocol: 'openai',
      upstream_model: 'gpt-4o-mini',
      tier_routed: 'gpt-4o->gpt-4o-mini',
      guard_alert: 'hourly_budget (blocked, $5.1000/$5.0000)',
      dialect: 'babel',
      role: 'system',
      decision: 'adopted',
      ratio: '-28.0%',
      cache_hit: false,
      redacted: false,
      elapsed_ms: 95,
      original: 'Prompt payload',
      compiled: 'Compact payload',
    };

    render(
      <ToastProvider>
        <RequestInspectorDrawer open loading={false} error={null} record={record} onClose={vi.fn()} />
      </ToastProvider>,
    );

    expect(screen.getByTestId('inspector-tier-routed')).toHaveTextContent(
      '快模型分流 · gpt-4o → gpt-4o-mini',
    );
    expect(screen.getByTestId('inspector-guard-alert')).toHaveTextContent(
      '护栏告警 · 小时预算 (blocked, $5.1000/$5.0000)',
    );
  });
});
