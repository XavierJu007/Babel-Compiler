import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { apiClient } from '../../api/client';
import type { ConfigResponse, XRayReport } from '../../api/types';
import { ToastProvider } from '../ui/ToastProvider';
import ContextXRayPanel from './ContextXRayPanel';

const SAMPLE_REPORT: XRayReport = {
  range: '24h',
  requests_analyzed: 42,
  total_tokens: 100000,
  saved_tokens: 28000,
  composition: {
    system_prompt: 15000,
    tool_schemas: 40000,
    file_reads: 25000,
    shell_logs: 10000,
    conversation: 10000,
  },
  mcp_servers: [
    {
      server: 'github-mcp-enterprise',
      defined_tools: 24,
      called_tools: 0,
      unused_tools: 24,
      call_count: 0,
      avg_tokens_per_turn: 3400,
      total_tokens: 27200,
      wasted_tokens: 27200,
      is_zombie: true,
    },
    {
      server: 'filesystem-mcp',
      defined_tools: 8,
      called_tools: 5,
      unused_tools: 3,
      call_count: 19,
      avg_tokens_per_turn: 1200,
      total_tokens: 12800,
      wasted_tokens: 4800,
      is_zombie: false,
    },
  ],
  file_hotspots: [
    {
      path: 'babel-go/internal/compression/very/long/nested/directory/file_read_delta.go',
      read_count: 7,
      total_tokens: 18500,
      saved_tokens: 11200,
      remaining_tokens: 7300,
    },
  ],
  recommendations: [
    {
      id: 'rec-zombie-mcp',
      severity: 'high',
      category: 'mcp_zombie',
      title: '关闭零调用僵尸 MCP 服务 github-mcp-enterprise',
      detail: '该服务声明了 24 个工具但近 24 小时从未被调用，每轮固定消耗约 3.4K tokens。',
      est_saved_tokens_per_turn: 3400,
      action_command: 'babel prewarm --workspace .',
    },
    {
      id: 'rec-statusline',
      severity: 'low',
      category: 'statusline',
      title: '安装 Claude Code 状态栏实时省流提示',
      detail: '在终端状态栏实时观察每轮压缩率与剩余上下文水位。',
      est_saved_tokens_per_turn: 0,
      action_command: 'babel install --statusline',
    },
  ],
  updated_at: '2026-12-25T10:15:00Z',
};

describe('ContextXRayPanel', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('renders graceful empty state when requests_analyzed === 0 or endpoint unavailable', () => {
    const onRetry = vi.fn();
    const { rerender } = render(
      <ContextXRayPanel
        report={{ ...SAMPLE_REPORT, requests_analyzed: 0 }}
        rangeLabel="近 24 小时"
        loading={false}
        error={null}
      />,
    );

    expect(screen.getByTestId('xray-empty-state')).toHaveTextContent('该时间窗口暂无上下文 X-Ray 样本');

    rerender(
      <ContextXRayPanel
        report={null}
        rangeLabel="近 24 小时"
        loading={false}
        error="HTTP 404"
        onRetry={onRetry}
      />,
    );

    expect(screen.getByTestId('xray-empty-state')).toHaveTextContent('上下文 X-Ray 暂不可用');
    fireEvent.click(screen.getByRole('button', { name: '重试加载 X-Ray' }));
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it('renders 5-segment stacked Token Composition bar, MCP zombie table, File Hotspots with break-all paths, and 1-click copy Recommendations', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText },
      configurable: true,
    });

    render(
      <ToastProvider>
        <ContextXRayPanel report={SAMPLE_REPORT} rangeLabel="近 24 小时" loading={false} error={null} />
      </ToastProvider>,
    );

    const panel = screen.getByTestId('context-xray-panel');
    expect(within(panel).getByRole('heading', { level: 2, name: '上下文 X-Ray 透视' }).className).toContain(
      'text-balance',
    );
    expect(panel).toHaveTextContent('已分析 42 次请求');

    // Stacked Token Composition bar
    const compBar = within(panel).getByTestId('xray-composition-bar');
    expect(within(compBar).getByTestId('xray-comp-segment-system_prompt')).toBeInTheDocument();
    expect(within(compBar).getByTestId('xray-comp-segment-tool_schemas')).toBeInTheDocument();
    expect(within(compBar).getByTestId('xray-comp-segment-file_reads')).toBeInTheDocument();
    expect(within(compBar).getByTestId('xray-comp-segment-shell_logs')).toBeInTheDocument();
    expect(within(compBar).getByTestId('xray-comp-segment-conversation')).toBeInTheDocument();

    expect(within(panel).getByTestId('xray-comp-legend-tool_schemas')).toHaveTextContent('40.0%');
    expect(within(panel).getByTestId('xray-comp-legend-file_reads')).toHaveTextContent('25.0%');

    // Tab 1: MCP Zombie Tool Ranking (default active)
    expect(within(panel).getByTestId('xray-zombie-summary')).toHaveTextContent('检测到 1 个零调用僵尸 MCP 服务');
    const mcpRows = within(panel).getAllByTestId('xray-mcp-row');
    expect(mcpRows).toHaveLength(2);
    expect(mcpRows[0]).toHaveAttribute('data-zombie', 'true');
    expect(mcpRows[0]).toHaveTextContent('github-mcp-enterprise');
    expect(mcpRows[0]).toHaveTextContent('0 / 24（全部 24 项闲置）');
    expect(mcpRows[0]).toHaveTextContent('27,200');
    expect(mcpRows[1]).toHaveAttribute('data-zombie', 'false');
    expect(mcpRows[1]).toHaveTextContent('5 / 8（3 项未用）');

    // Tab 2: Repeated File Read Hotspots
    fireEvent.click(within(panel).getByRole('tab', { name: /重复读文件热点/ }));
    const fileRows = within(panel).getAllByTestId('xray-file-row');
    expect(fileRows).toHaveLength(1);
    expect(fileRows[0]).toHaveTextContent('7 次');
    expect(fileRows[0]).toHaveTextContent('18,500');
    expect(fileRows[0]).toHaveTextContent('11,200 (-61%)');
    const pathEl = within(fileRows[0]).getByText(
      'babel-go/internal/compression/very/long/nested/directory/file_read_delta.go',
    );
    expect(pathEl.className).toContain('break-all');
    expect(pathEl.className).toContain('min-w-0');

    // Tab 3: Recommendations with 1-click copy
    fireEvent.click(within(panel).getByRole('tab', { name: /减脂建议/ }));
    const recItems = within(panel).getAllByTestId('xray-rec-item');
    expect(recItems).toHaveLength(2);
    expect(recItems[0]).toHaveTextContent('预计每轮可省 ~3.4K tok');
    expect(recItems[0]).toHaveTextContent('babel prewarm --workspace .');

    fireEvent.click(within(recItems[0]).getByRole('button', { name: '复制命令 babel prewarm --workspace .' }));
    await waitFor(() => {
      expect(writeText).toHaveBeenCalledWith('babel prewarm --workspace .');
      expect(within(recItems[0]).getByText('已复制')).toBeInTheDocument();
    });
  });

  it('maps all backend X-Ray recommendation categories (file_reread, shell_bloat, cold_passthrough) to Chinese labels without snake_case leakage', () => {
    const reportWithAllCategories: XRayReport = {
      ...SAMPLE_REPORT,
      recommendations: [
        {
          id: 'rec-file-reread',
          severity: 'high',
          category: 'file_reread',
          title: '同一源码文件在会话内重复读取 6 次',
          detail: '开启增量折叠可减少重复文件内容占用。',
          est_saved_tokens_per_turn: 4200,
        },
        {
          id: 'rec-shell-bloat',
          severity: 'medium',
          category: 'shell_bloat',
          title: '终端测试日志占比过高',
          detail: '建议启用 epoch 工具输出蒸馏精简历史 shell 日志。',
          est_saved_tokens_per_turn: 2100,
        },
        {
          id: 'rec-cold-passthrough',
          severity: 'low',
          category: 'cold_passthrough',
          title: '预热工作区提示词消除首轮冷透传',
          detail: '运行 babel prewarm 提前编译常见系统提示词。',
          est_saved_tokens_per_turn: 1500,
          action_command: 'babel prewarm --workspace .',
        },
      ],
    };

    render(
      <ToastProvider>
        <ContextXRayPanel report={reportWithAllCategories} rangeLabel="近 24 小时" loading={false} error={null} />
      </ToastProvider>,
    );

    const panel = screen.getByTestId('context-xray-panel');
    fireEvent.click(within(panel).getByRole('tab', { name: /减脂建议/ }));

    const recItems = within(panel).getAllByTestId('xray-rec-item');
    expect(recItems).toHaveLength(3);
    expect(recItems[0]).toHaveTextContent('高优先 · 文件重复读取');
    expect(recItems[0]).not.toHaveTextContent('file_reread');
    expect(recItems[1]).toHaveTextContent('中优先 · 终端日志膨胀');
    expect(recItems[1]).not.toHaveTextContent('shell_bloat');
    expect(recItems[2]).toHaveTextContent('低优先 · 首轮预热优化');
    expect(recItems[2]).not.toHaveTextContent('cold_passthrough');
  });

  it('guards mobile 390px MCP and File Hotspots tables with min-w-[600px]/min-w-[540px] and whitespace-nowrap headers/cells', () => {
    render(
      <ToastProvider>
        <ContextXRayPanel
          report={SAMPLE_REPORT}
          rangeLabel="近 24 小时"
          loading={false}
          error={null}
          mcpToolPolicy={{}}
        />
      </ToastProvider>,
    );

    const panel = screen.getByTestId('context-xray-panel');

    // Tab 1: MCP table (6 columns including 操作)
    const mcpTable = within(panel).getByRole('table');
    expect(mcpTable.className).toContain('min-w-[600px]');
    const mcpHeaders = within(mcpTable).getAllByRole('columnheader');
    expect(mcpHeaders).toHaveLength(6);
    expect(mcpHeaders[5]).toHaveTextContent('操作');
    for (const th of mcpHeaders) {
      expect(th.className).toContain('whitespace-nowrap');
    }
    const mcpCells = within(within(mcpTable).getAllByTestId('xray-mcp-row')[0]).getAllByRole('cell');
    expect(mcpCells).toHaveLength(6);
    for (const td of mcpCells) {
      expect(td.className).toContain('whitespace-nowrap');
    }

    // Tab 2: File Hotspots table
    fireEvent.click(within(panel).getByRole('tab', { name: /重复读文件热点/ }));
    const fileTable = within(panel).getByRole('table');
    expect(fileTable.className).toContain('min-w-[540px]');
    for (const th of within(fileTable).getAllByRole('columnheader')) {
      expect(th.className).toContain('whitespace-nowrap');
    }
    const fileCells = within(within(fileTable).getAllByTestId('xray-file-row')[0]).getAllByRole('cell');
    expect(fileCells).toHaveLength(5);
    expect(fileCells[0].className).toContain('min-w-[180px]');
    expect(
      within(fileCells[0]).getByTitle(
        'babel-go/internal/compression/very/long/nested/directory/file_read_delta.go',
      ),
    ).toBeInTheDocument();
    for (const td of fileCells.slice(1)) {
      expect(td.className).toContain('whitespace-nowrap');
    }
  });

  it('supports 1-click MCP block/unblock via POST /api/xray/mcp-policy, renders — for builtin, and rolls back on failure', async () => {
    const reportWithBuiltin: XRayReport = {
      ...SAMPLE_REPORT,
      mcp_servers: [
        {
          server: 'mcp__playwright',
          defined_tools: 18,
          called_tools: 0,
          unused_tools: 18,
          call_count: 0,
          avg_tokens_per_turn: 3200,
          total_tokens: 19200,
          wasted_tokens: 19200,
          is_zombie: true,
        },
        {
          server: 'mcp__github',
          defined_tools: 6,
          called_tools: 2,
          unused_tools: 4,
          call_count: 5,
          avg_tokens_per_turn: 900,
          total_tokens: 5400,
          wasted_tokens: 3600,
          is_zombie: false,
        },
        {
          server: 'builtin',
          defined_tools: 10,
          called_tools: 6,
          unused_tools: 4,
          call_count: 24,
          avg_tokens_per_turn: 1100,
          total_tokens: 6600,
          wasted_tokens: 2000,
          is_zombie: false,
        },
      ],
    };

    vi.spyOn(apiClient, 'getConfig').mockResolvedValueOnce({
      active_profile: 'main',
      config_path: '~/.babel_config.json',
      cache_path: '~/.babel_cache.json',
      cache_count: 0,
      cache_bytes: 0,
      token_encodings: ['o200k_base'],
      validation_modes: ['compare'],
      profiles: {
        main: {
          name: 'main',
          api_key_masked: '',
          has_api_key: false,
          base_url: '',
          model: '',
          upstream_url: '',
          upstream_openai: '',
          upstream_anthropic: '',
          upstream_gemini: '',
          token_encoding: 'o200k_base',
          validation_mode: 'compare',
          reader_profile: '',
          audit_profile: '',
          fallback_profile: '',
          disable_thinking: false,
          reasoning_effort: '',
          compiler_input_usd_per_1m: 0,
          compiler_output_usd_per_1m: 0,
          consumer_input_usd_per_1m: 0,
          cache_read_discount: 0,
          mcp_tool_policy: {
            blocked_servers: ['mcp__github'],
          },
        },
      },
    } as ConfigResponse);

    const updateSpy = vi
      .spyOn(apiClient, 'updateMCPPolicy')
      .mockResolvedValueOnce({
        ok: true,
        mcp_tool_policy: {
          blocked_servers: ['mcp__github', 'mcp__playwright'],
        },
      })
      .mockResolvedValueOnce({
        ok: true,
        mcp_tool_policy: {
          blocked_servers: ['mcp__playwright'],
        },
      })
      .mockRejectedValueOnce(new Error('服务不可用'));

    const onPolicyChange = vi.fn();

    render(
      <ToastProvider>
        <ContextXRayPanel
          report={reportWithBuiltin}
          rangeLabel="近 24 小时"
          loading={false}
          error={null}
          onMCPPolicyChange={onPolicyChange}
        />
      </ToastProvider>,
    );

    // Wait for lazy getConfig hydration: mcp__github should already show 恢复
    await waitFor(() => {
      expect(screen.getByTestId('xray-mcp-action-mcp__github')).toHaveTextContent('恢复');
    });

    // builtin renders — and has no block button
    const rows = screen.getAllByTestId('xray-mcp-row');
    expect(within(rows[2]).getByTestId('xray-mcp-builtin-dash')).toHaveTextContent('—');
    expect(within(rows[2]).queryByRole('button')).not.toBeInTheDocument();

    // 1-click block mcp__playwright
    const playwrightBtn = screen.getByRole('button', { name: '屏蔽 MCP 服务 mcp__playwright' });
    expect(playwrightBtn.className).toContain('rounded-[4px]');
    expect(playwrightBtn).toHaveTextContent('屏蔽');
    fireEvent.click(playwrightBtn);

    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledWith({
        action: 'block_server',
        server: 'mcp__playwright',
        profile: 'main',
      });
      expect(screen.getByTestId('xray-mcp-action-mcp__playwright')).toHaveTextContent('恢复');
      expect(rows[0]).toHaveAttribute('data-blocked', 'true');
      expect(screen.getByText('已屏蔽 MCP 服务 mcp__playwright')).toBeInTheDocument();
    });
    expect(onPolicyChange).toHaveBeenCalledWith({
      blocked_servers: ['mcp__github', 'mcp__playwright'],
    });

    // 1-click unblock mcp__github
    fireEvent.click(screen.getByRole('button', { name: '恢复 MCP 服务 mcp__github' }));
    await waitFor(() => {
      expect(updateSpy).toHaveBeenCalledWith({
        action: 'unblock_server',
        server: 'mcp__github',
        profile: 'main',
      });
      expect(screen.getByTestId('xray-mcp-action-mcp__github')).toHaveTextContent('屏蔽');
      expect(rows[1]).toHaveAttribute('data-blocked', 'false');
      expect(screen.getByText('已恢复 MCP 服务 mcp__github')).toBeInTheDocument();
    });

    // Failure rolls back optimistic state cleanly and shows error toast
    fireEvent.click(screen.getByRole('button', { name: '屏蔽 MCP 服务 mcp__github' }));
    await waitFor(() => {
      expect(screen.getByText('屏蔽 MCP 服务 mcp__github 失败')).toBeInTheDocument();
      expect(screen.getByTestId('xray-mcp-action-mcp__github')).toHaveTextContent('屏蔽');
      expect(rows[1]).toHaveAttribute('data-blocked', 'false');
    });
  });
});
