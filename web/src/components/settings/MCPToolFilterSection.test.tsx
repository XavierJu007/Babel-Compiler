import { useState } from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import {
  createEmptyMCPToolPolicyDraft,
  mcpPolicyDraftToInput,
  safeMCPPolicyToDraft,
  type MCPToolPolicyDraft,
} from '../../features/settings/useSettingsDraft';
import MCPToolFilterSection from './MCPToolFilterSection';

function StatefulHarness({
  initial = createEmptyMCPToolPolicyDraft(),
  onApply,
  onReset,
  strategyPreset = 'balanced',
}: {
  initial?: MCPToolPolicyDraft;
  onApply?: (latest: MCPToolPolicyDraft) => void;
  onReset?: () => void;
  strategyPreset?: 'local_only' | 'instant' | 'balanced' | 'custom' | 'compat_default';
}) {
  const [policy, setPolicy] = useState<MCPToolPolicyDraft>(initial);
  const [dirty, setDirty] = useState(false);

  return (
    <MCPToolFilterSection
      policy={policy}
      policyDirty={dirty}
      strategyPreset={strategyPreset}
      isOffline={false}
      isSubmitting={false}
      canQuickApply={true}
      onChange={(next) => {
        setPolicy(next);
        setDirty(true);
      }}
      onApplyPolicy={onApply ? () => onApply(policy) : undefined}
      onResetPolicy={
        onReset
          ? () => {
              setPolicy(initial);
              setDirty(false);
              onReset();
            }
          : undefined
      }
    />
  );
}

describe('MCPToolFilterSection', () => {
  it('adds/removes blocked_servers and allowed_servers with square rounded-[4px] tags and rejects builtin', () => {
    const applied = vi.fn();
    render(<StatefulHarness onApply={applied} />);

    const section = screen.getByTestId('mcp-tool-filter-section');
    const heading = within(section).getByRole('heading', { level: 3, name: 'MCP 工具过滤与按需动态注入' });
    expect(heading.className).toContain('text-balance');

    // Rejects adding builtin to blocked_servers
    const blockedInput = screen.getByLabelText('添加已屏蔽 MCP 服务');
    fireEvent.change(blockedInput, { target: { value: 'builtin' } });
    fireEvent.keyDown(blockedInput, { key: 'Enter' });
    expect(screen.getByTestId('mcp-blocked-error')).toHaveTextContent('builtin 不可屏蔽');

    // Add mcp__playwright to blocked_servers
    fireEvent.change(blockedInput, { target: { value: 'mcp__playwright' } });
    fireEvent.click(screen.getByRole('button', { name: '添加已屏蔽 MCP 服务按钮' }));
    const blockedTag = screen.getByTestId('mcp-blocked-tag-mcp__playwright');
    expect(blockedTag).toHaveTextContent('mcp__playwright');
    expect(blockedTag.className).toContain('rounded-[4px]');
    expect(blockedTag.className).not.toContain('rounded-full');

    // Rejects case-insensitive duplicate
    fireEvent.change(blockedInput, { target: { value: 'MCP__PLAYWRIGHT' } });
    fireEvent.keyDown(blockedInput, { key: 'Enter' });
    expect(screen.getByTestId('mcp-blocked-error')).toHaveTextContent('已在屏蔽列表中');

    // Add mcp__github to allowed_servers via Enter
    const allowedInput = screen.getByLabelText('添加白名单常驻 MCP 服务');
    fireEvent.change(allowedInput, { target: { value: 'mcp__github' } });
    fireEvent.keyDown(allowedInput, { key: 'Enter' });
    const allowedTag = screen.getByTestId('mcp-allowed-tag-mcp__github');
    expect(allowedTag).toHaveTextContent('mcp__github');
    expect(allowedTag.className).toContain('rounded-[4px]');
    expect(allowedTag.className).not.toContain('rounded-full');

    // Remove blocked tag
    fireEvent.click(screen.getByRole('button', { name: '移除已屏蔽服务 mcp__playwright' }));
    expect(screen.queryByTestId('mcp-blocked-tag-mcp__playwright')).not.toBeInTheDocument();

    // Quick apply receives latest policy
    fireEvent.click(screen.getByRole('button', { name: '立即应用过滤' }));
    expect(applied).toHaveBeenCalledWith(
      expect.objectContaining({
        blockedServers: [],
        allowedServers: ['mcp__github'],
        dynamicMode: 'off',
      }),
    );
  });

  it('toggles 3-option dynamic_mode segmented control, shows/validates max_dynamic_tools (4..200), and displays safety boundary hint', () => {
    const applied = vi.fn();
    render(<StatefulHarness onApply={applied} strategyPreset="local_only" />);

    // Dynamic mode group uses flat grid (no outer card wrapper) with bordered inactive options
    const modeGroup = screen.getByTestId('mcp-dynamic-mode-group');
    const modeGroupClasses = modeGroup.className.split(/\s+/);
    expect(modeGroupClasses).toEqual(expect.arrayContaining(['grid', 'grid-cols-1', 'gap-1.5', 'sm:grid-cols-3']));
    expect(modeGroupClasses).not.toContain('border');
    expect(modeGroupClasses).not.toContain('bg-[var(--bg-inset)]');
    expect(modeGroupClasses).not.toContain('p-1');

    // Default off hides max_dynamic_tools input
    const offBtn = screen.getByTestId('mcp-dynamic-mode-off');
    const monotonicBtn = screen.getByTestId('mcp-dynamic-mode-monotonic');
    expect(offBtn).toHaveAttribute('aria-pressed', 'true');
    expect(monotonicBtn.className).toContain('border-[var(--border-hairline)]');
    expect(monotonicBtn.className).toContain('bg-[var(--bg-inset)]');
    expect(screen.queryByTestId('mcp-max-dynamic-tools-row')).not.toBeInTheDocument();

    // Safety boundary hint explains local_only/passthrough & already-called tool protection
    const hint = screen.getByTestId('mcp-tool-filter-hint');
    expect(hint).toHaveTextContent('local_only');
    expect(hint).toHaveTextContent('passthrough');
    expect(hint).toHaveTextContent('已调用过的历史工具');

    // Switch to monotonic -> reveals max_dynamic_tools with default 24
    fireEvent.click(screen.getByRole('button', { name: '会话单调只增（推荐·缓存友好）' }));
    expect(screen.getByTestId('mcp-dynamic-mode-monotonic')).toHaveAttribute('aria-pressed', 'true');
    const maxInput = screen.getByLabelText('动态注入工具上限') as HTMLInputElement;
    expect(maxInput.value).toBe('24');

    // Out-of-range values (<4 or >200) show inline error and disable quick apply
    const applyBtn = screen.getByRole('button', { name: '立即应用过滤' });
    fireEvent.change(maxInput, { target: { value: '3' } });
    expect(screen.getByTestId('mcp-max-dynamic-tools-error')).toHaveTextContent('4');
    expect(applyBtn).toBeDisabled();

    fireEvent.change(maxInput, { target: { value: '250' } });
    expect(screen.getByTestId('mcp-max-dynamic-tools-error')).toHaveTextContent('200');
    expect(applyBtn).toBeDisabled();

    // Valid value 36 enables quick apply
    fireEvent.change(maxInput, { target: { value: '36' } });
    expect(screen.queryByTestId('mcp-max-dynamic-tools-error')).not.toBeInTheDocument();
    expect(applyBtn).not.toBeDisabled();

    // Switch to per_turn keeps input visible and serializes cleanly
    fireEvent.click(screen.getByRole('button', { name: '每轮精确裁剪（无缓存中转站）' }));
    expect(screen.getByTestId('mcp-dynamic-mode-per_turn')).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(applyBtn);
    expect(applied).toHaveBeenCalledWith(
      expect.objectContaining({
        dynamicMode: 'per_turn',
        maxDynamicToolsInput: '36',
      }),
    );

    // Serialization preserves blocked_tools from CLI and maps fields 1:1
    const hydrated = safeMCPPolicyToDraft({
      blocked_servers: ['mcp__linear', 'builtin'],
      blocked_tools: ['mcp__github__delete_*'],
      allowed_servers: ['mcp__github'],
      dynamic_mode: 'monotonic',
      max_dynamic_tools: 40,
    });
    expect(mcpPolicyDraftToInput(hydrated)).toEqual({
      blocked_servers: ['mcp__linear'],
      blocked_tools: ['mcp__github__delete_*'],
      allowed_servers: ['mcp__github'],
      dynamic_mode: 'monotonic',
      max_dynamic_tools: 40,
    });
  });
});
