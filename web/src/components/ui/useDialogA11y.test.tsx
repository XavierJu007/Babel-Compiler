import { useRef, useState } from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import App from '../../App';
import ConfirmDialog from './ConfirmDialog';
import { isAnyDialogOpen, useDialogA11y } from './useDialogA11y';

function DialogHarness() {
  const [open, setOpen] = useState(false);
  const [nestedOpen, setNestedOpen] = useState(false);
  const dialogRef = useRef<HTMLDivElement>(null);
  const nestedRef = useRef<HTMLDivElement>(null);

  useDialogA11y({
    open,
    containerRef: dialogRef,
    onClose: () => setOpen(false),
  });

  useDialogA11y({
    open: nestedOpen,
    containerRef: nestedRef,
    onClose: () => setNestedOpen(false),
  });

  return (
    <div>
      <button type="button" onClick={() => setOpen(true)}>
        打开主弹窗
      </button>
      <button type="button">背景按钮</button>

      {open && (
        <div ref={dialogRef} role="dialog" aria-modal="true" aria-label="主弹窗">
          <button type="button" onClick={() => setNestedOpen(true)}>
            打开嵌套弹窗
          </button>
          <button type="button">中间按钮</button>
          <button type="button" onClick={() => setOpen(false)}>
            关闭主弹窗
          </button>
        </div>
      )}

      {nestedOpen && (
        <div ref={nestedRef} role="dialog" aria-modal="true" aria-label="嵌套弹窗">
          <button type="button" onClick={() => setNestedOpen(false)}>
            关闭嵌套弹窗
          </button>
        </div>
      )}
    </div>
  );
}

describe('useDialogA11y', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it('captures/restores activeElement, traps Tab/Shift+Tab, and isolates stacked Escape', async () => {
    const bgEscapeSpy = vi.fn();
    window.addEventListener('keydown', (e) => {
      if (e.key === 'Escape') bgEscapeSpy();
    });

    render(<DialogHarness />);

    const trigger = screen.getByRole('button', { name: '打开主弹窗' });
    trigger.focus();
    expect(document.activeElement).toBe(trigger);
    expect(isAnyDialogOpen()).toBe(false);

    fireEvent.click(trigger);
    expect(isAnyDialogOpen()).toBe(true);

    const openNestedBtn = screen.getByRole('button', { name: '打开嵌套弹窗' });
    const closeMainBtn = screen.getByRole('button', { name: '关闭主弹窗' });
    expect(document.activeElement).toBe(openNestedBtn);

    // Shift+Tab from first wraps to last
    fireEvent.keyDown(openNestedBtn, { key: 'Tab', shiftKey: true });
    expect(document.activeElement).toBe(closeMainBtn);

    // Tab from last wraps to first
    fireEvent.keyDown(closeMainBtn, { key: 'Tab' });
    expect(document.activeElement).toBe(openNestedBtn);

    // Open stacked nested dialog
    fireEvent.click(openNestedBtn);
    const closeNestedBtn = screen.getByRole('button', { name: '关闭嵌套弹窗' });
    expect(document.activeElement).toBe(closeNestedBtn);

    // First Escape closes ONLY nested dialog, isolates from main dialog & background listener
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(screen.queryByRole('dialog', { name: '嵌套弹窗' })).not.toBeInTheDocument();
    expect(screen.getByRole('dialog', { name: '主弹窗' })).toBeInTheDocument();
    expect(document.activeElement).toBe(openNestedBtn);
    expect(bgEscapeSpy).not.toHaveBeenCalled();

    // Second Escape closes main dialog and restores focus to trigger
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(screen.queryByRole('dialog', { name: '主弹窗' })).not.toBeInTheDocument();
    expect(document.activeElement).toBe(trigger);
    expect(isAnyDialogOpen()).toBe(false);
    expect(bgEscapeSpy).not.toHaveBeenCalled();
  });

  it('suppresses background Cmd+K and ? hotkeys while ConfirmDialog is open in App', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(JSON.stringify({ status: 'ok', circuit: { state: 'CLOSED' }, metrics: {} }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    const onCancel = vi.fn();
    const { rerender } = render(
      <>
        <App />
        <ConfirmDialog
          open
          title="危险操作确认"
          onConfirm={vi.fn()}
          onCancel={onCancel}
        />
      </>,
    );

    const confirm = await screen.findByRole('dialog', { name: '危险操作确认' });
    expect(document.activeElement).toBe(within(confirm).getByRole('button', { name: '取消' }));

    // Cmd+K and ? must NOT open CommandPalette or ShortcutsModal while ConfirmDialog is open
    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    fireEvent.keyDown(window, { key: '?' });
    expect(screen.queryByRole('dialog', { name: '命令面板' })).not.toBeInTheDocument();
    expect(screen.queryByRole('dialog', { name: '快捷键参考' })).not.toBeInTheDocument();

    // Escape closes ConfirmDialog cleanly
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(onCancel).toHaveBeenCalledTimes(1);

    rerender(
      <>
        <App />
        <ConfirmDialog
          open={false}
          title="危险操作确认"
          onConfirm={vi.fn()}
          onCancel={onCancel}
        />
      </>,
    );

    // Once ConfirmDialog closes, ? works again
    fireEvent.keyDown(window, { key: '?' });
    await waitFor(() => {
      expect(screen.getByRole('dialog', { name: '快捷键参考' })).toBeInTheDocument();
    });
  });

  it('does not steal focus from the top stacked dialog when an underlying dialog closes', () => {
    function StackedOutOfOrderHarness() {
      const [baseOpen, setBaseOpen] = useState(false);
      const [topOpen, setTopOpen] = useState(false);
      const baseRef = useRef<HTMLDivElement>(null);
      const topRef = useRef<HTMLDivElement>(null);

      useDialogA11y({ open: baseOpen, containerRef: baseRef, onClose: () => setBaseOpen(false) });
      useDialogA11y({ open: topOpen, containerRef: topRef, onClose: () => setTopOpen(false) });

      return (
        <div>
          <button type="button" onClick={() => setBaseOpen(true)}>
            打开底层弹窗
          </button>
          <button type="button" onClick={() => setBaseOpen(false)}>
            外部关闭底层弹窗
          </button>
          {baseOpen && (
            <div ref={baseRef} role="dialog" aria-modal="true" aria-label="底层弹窗">
              <button type="button" onClick={() => setTopOpen(true)}>
                打开顶层弹窗
              </button>
            </div>
          )}
          {topOpen && (
            <div ref={topRef} role="dialog" aria-modal="true" aria-label="顶层弹窗">
              <button type="button" onClick={() => setTopOpen(false)}>
                关闭顶层弹窗
              </button>
            </div>
          )}
        </div>
      );
    }

    render(<StackedOutOfOrderHarness />);

    const openBaseBtn = screen.getByRole('button', { name: '打开底层弹窗' });
    openBaseBtn.focus();
    fireEvent.click(openBaseBtn);

    const openTopBtn = screen.getByRole('button', { name: '打开顶层弹窗' });
    expect(document.activeElement).toBe(openTopBtn);
    fireEvent.click(openTopBtn);

    const closeTopBtn = screen.getByRole('button', { name: '关闭顶层弹窗' });
    expect(document.activeElement).toBe(closeTopBtn);

    // Close the underlying dialog while the top dialog stays open
    fireEvent.click(screen.getByRole('button', { name: '外部关闭底层弹窗' }));
    expect(screen.queryByRole('dialog', { name: '底层弹窗' })).not.toBeInTheDocument();
    expect(screen.getByRole('dialog', { name: '顶层弹窗' })).toBeInTheDocument();
    expect(document.activeElement).toBe(closeTopBtn);
  });

  it('skips disabled or hidden initialFocus* targets and falls back to focusables[0] or ConfirmDialog container when loading', () => {
    function DisabledPreferredHarness() {
      const containerRef = useRef<HTMLDivElement>(null);
      const disabledRef = useRef<HTMLButtonElement>(null);
      useDialogA11y({
        open: true,
        containerRef,
        onClose: vi.fn(),
        initialFocusRef: disabledRef,
      });
      return (
        <div ref={containerRef} role="dialog" aria-modal="true" aria-label="首选禁用回退弹窗">
          <button ref={disabledRef} type="button" disabled>
            禁用首选按钮
          </button>
          <div hidden>
            <button type="button">隐藏按钮</button>
          </div>
          <div aria-hidden="true">
            <button type="button">无障碍隐藏按钮</button>
          </div>
          <button type="button">首个可用按钮</button>
        </div>
      );
    }

    const { unmount } = render(<DisabledPreferredHarness />);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: '首个可用按钮' }));
    unmount();

    render(
      <div>
        <button type="button">外部触发器</button>
        <ConfirmDialog
          open
          loading
          title="加载中的确认弹窗"
          onConfirm={vi.fn()}
          onCancel={vi.fn()}
        />
      </div>,
    );

    const loadingDialog = screen.getByRole('dialog', { name: '加载中的确认弹窗' });
    expect(document.activeElement).toBe(loadingDialog);
  });
});
