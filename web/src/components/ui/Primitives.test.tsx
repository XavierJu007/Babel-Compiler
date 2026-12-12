import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import DecryptedText from '../react-bits/DecryptedText';
import BabelLatticeCanvas from '../three/BabelLatticeCanvas';
import ConfirmDialog from './ConfirmDialog';
import DiffViewer, { computeTokenDiff } from './DiffViewer';
import { ToastProvider, useToast } from './ToastProvider';

function ToastHarness() {
  const { pushToast, clearToasts } = useToast();
  return (
    <div>
      <button
        type="button"
        onClick={() => pushToast({ title: '配置已保存', description: '已热重载主方案', tone: 'ok', durationMs: 2500 })}
      >
        发送成功通知
      </button>
      <button
        type="button"
        onClick={() => pushToast({ title: '熔断已触发', tone: 'warn', durationMs: 0 })}
      >
        发送常驻警告
      </button>
      <button type="button" onClick={clearToasts}>
        外部清空
      </button>
    </div>
  );
}

describe('Wave 32 UI Primitives & Visual Components', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it('renders ConfirmDialog portaled to body and handles confirm, cancel, Escape, and backdrop', () => {
    const onConfirm = vi.fn();
    const onCancel = vi.fn();

    const { rerender } = render(
      <ConfirmDialog
        open
        title="清空审计历史"
        description="该操作将永久删除本地保存的 30 天历史记录。"
        confirmLabel="确认清空"
        cancelLabel="保留"
        onConfirm={onConfirm}
        onCancel={onCancel}
      />,
    );

    const dialog = screen.getByRole('dialog', { name: '清空审计历史' });
    expect(dialog.parentElement?.parentElement).toBe(document.body);

    fireEvent.click(within(dialog).getByRole('button', { name: '确认清空' }));
    expect(onConfirm).toHaveBeenCalledTimes(1);

    fireEvent.click(within(dialog).getByRole('button', { name: '保留' }));
    expect(onCancel).toHaveBeenCalledTimes(1);

    fireEvent.keyDown(window, { key: 'Escape' });
    expect(onCancel).toHaveBeenCalledTimes(2);

    // Backdrop click
    fireEvent.click(dialog.parentElement!);
    expect(onCancel).toHaveBeenCalledTimes(3);

    rerender(
      <ConfirmDialog
        open={false}
        title="清空审计历史"
        onConfirm={onConfirm}
        onCancel={onCancel}
      />,
    );
    expect(screen.queryByRole('dialog', { name: '清空审计历史' })).not.toBeInTheDocument();
  });

  it('manages ToastProvider queue with auto-dismiss, manual dismiss, and clear queue', () => {
    vi.useFakeTimers();
    render(
      <ToastProvider>
        <ToastHarness />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByRole('button', { name: '发送成功通知' }));
    const toast = screen.getByRole('status');
    expect(toast).toHaveTextContent('配置已保存');
    expect(toast).toHaveTextContent('已热重载主方案');

    // Auto-dismiss after 2500ms
    act(() => {
      vi.advanceTimersByTime(2600);
    });
    expect(screen.queryByRole('status')).not.toBeInTheDocument();

    // Queue multiple + manual dismiss + clear all
    fireEvent.click(screen.getByRole('button', { name: '发送成功通知' }));
    fireEvent.click(screen.getByRole('button', { name: '发送常驻警告' }));
    expect(screen.getAllByRole('status')).toHaveLength(2);

    const dismissBtns = screen.getAllByRole('button', { name: '关闭通知' });
    fireEvent.click(dismissBtns[0]);
    expect(screen.getAllByRole('status')).toHaveLength(1);
    expect(screen.getByRole('status')).toHaveTextContent('熔断已触发');

    fireEvent.click(screen.getByRole('button', { name: '发送成功通知' }));
    expect(screen.getAllByRole('status')).toHaveLength(2);
    fireEvent.click(screen.getByRole('button', { name: /清空全部/ }));
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });

  it('computes token-level LCS diff in side-by-side and unified modes and guards huge strings', () => {
    const { container } = render(
      <DiffViewer
        original={'Please strictly validate every JSON input field.\nKeep comments intact.'}
        compiled={'Validate JSON input fields.\nKeep comments intact.'}
      />,
    );

    // Side-by-side highlights deleted and inserted token spans
    const removedTokens = container.querySelectorAll('[data-diff-token="remove"]');
    const addedTokens = container.querySelectorAll('[data-diff-token="add"]');
    expect(removedTokens.length).toBeGreaterThan(0);
    expect(addedTokens.length).toBeGreaterThan(0);

    // Switch to unified mode and verify token diff persists
    fireEvent.click(screen.getByRole('button', { name: '统一' }));
    expect(screen.getByText(/统一差异/)).toBeInTheDocument();
    expect(container.querySelectorAll('[data-diff-token="remove"]').length).toBeGreaterThan(0);
    expect(container.querySelectorAll('[data-diff-token="add"]').length).toBeGreaterThan(0);

    // Huge single-line token guard fallback remains fast and accurate on prefix/suffix
    const hugeLeft = `prefix ${Array.from({ length: 400 }, (_, i) => `a${i}`).join(' ')} suffix`;
    const hugeRight = `prefix ${Array.from({ length: 400 }, (_, i) => `b${i}`).join(' ')} suffix`;
    const fallback = computeTokenDiff(hugeLeft, hugeRight);
    expect(fallback.left[0]).toEqual({ kind: 'same', text: 'prefix ' });
    expect(fallback.left[fallback.left.length - 1]).toEqual({ kind: 'same', text: ' suffix' });
  });

  it('keeps DecryptedText crisp immediately when animateOn="view"', () => {
    render(
      <h1>
        <DecryptedText text="透明代理" animateOn="view" />
      </h1>,
    );
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('透明代理');
  });

  it('keeps BabelLatticeCanvas non-interactive by default and exposes interactive showcase attributes', async () => {
    const { container, rerender } = render(<BabelLatticeCanvas theme="night" />);
    await waitFor(() => {
      const svg = container.querySelector('[data-lattice-mode="static-fallback"]');
      expect(svg).not.toBeNull();
      expect(svg?.getAttribute('data-lattice-interactive')).toBe('false');
      expect(svg?.getAttribute('class')).toContain('pointer-events-none');
    });

    rerender(<BabelLatticeCanvas theme="light" interactive />);
    await waitFor(() => {
      const svg = container.querySelector('[data-lattice-mode="static-fallback"]');
      expect(svg?.getAttribute('data-lattice-interactive')).toBe('true');
      expect(svg?.getAttribute('aria-label')).toBe('Babel 语义晶格静态视图');
    });
  });
});
