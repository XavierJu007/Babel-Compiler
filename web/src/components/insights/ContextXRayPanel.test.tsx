import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { XRayReport } from '../../api/types';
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
});
