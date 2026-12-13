import { useState } from 'react';
import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import ConfirmDialog from './ConfirmDialog';

function AsyncConfirmHarness({
  closeOnResolve = true,
  onResolveReady,
  onCancelSpy,
}: {
  closeOnResolve?: boolean;
  onResolveReady?: (resolve: () => void) => void;
  onCancelSpy?: () => void;
}) {
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);

  const handleConfirm = () => {
    setLoading(true);
    return new Promise<void>((resolve) => {
      onResolveReady?.(() => {
        setLoading(false);
        if (closeOnResolve) {
          setOpen(false);
        }
        resolve();
      });
    });
  };

  return (
    <div>
      <button type="button" onClick={() => setOpen(true)}>
        清空历史记录
      </button>
      <ConfirmDialog
        open={open}
        loading={loading}
        title="确认清空历史记录"
        description="清空后不可恢复。"
        confirmLabel="确认清空"
        cancelLabel="取消"
        onConfirm={handleConfirm}
        onCancel={() => {
          onCancelSpy?.();
          setOpen(false);
        }}
      />
    </div>
  );
}

describe('ConfirmDialog', () => {
  it('retains focus on dialog container while loading=true, blocks Escape until loading=false, and restores focus on close', async () => {
    let finishAsync: (() => void) | undefined;
    const onCancelSpy = vi.fn();

    render(
      <AsyncConfirmHarness
        closeOnResolve={false}
        onResolveReady={(resolve) => {
          finishAsync = resolve;
        }}
        onCancelSpy={onCancelSpy}
      />,
    );

    const trigger = screen.getByRole('button', { name: '清空历史记录' });
    trigger.focus();
    expect(document.activeElement).toBe(trigger);

    fireEvent.click(trigger);

    const dialog = screen.getByRole('dialog', { name: '确认清空历史记录' });
    expect(dialog).toHaveAttribute('tabindex', '-1');
    const cancelBtn = within(dialog).getByRole('button', { name: '取消' });
    const confirmBtn = within(dialog).getByRole('button', { name: '确认清空' });
    expect(document.activeElement).toBe(cancelBtn);

    // Simulate user clicking confirm: focus is on confirm button before async loading starts
    confirmBtn.focus();
    expect(document.activeElement).toBe(confirmBtn);
    fireEvent.click(confirmBtn);

    expect(confirmBtn).toBeDisabled();
    expect(cancelBtn).toBeDisabled();
    expect(document.activeElement).toBe(dialog);
    expect(document.activeElement).not.toBe(document.body);

    // Escape and Tab while loading=true stay blocked and keep focus on the dialog container
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(onCancelSpy).not.toHaveBeenCalled();
    expect(screen.getByRole('dialog', { name: '确认清空历史记录' })).toBeInTheDocument();
    expect(document.activeElement).toBe(dialog);

    fireEvent.keyDown(window, { key: 'Tab' });
    expect(document.activeElement).toBe(dialog);

    // Finish async transition -> loading becomes false while dialog remains open
    await act(async () => {
      finishAsync?.();
    });

    expect(confirmBtn).not.toBeDisabled();
    expect(cancelBtn).not.toBeDisabled();

    // Now Escape closes cleanly and restores focus to the trigger
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(onCancelSpy).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('dialog', { name: '确认清空历史记录' })).not.toBeInTheDocument();
    expect(document.activeElement).toBe(trigger);
  });

  it('restores focus to trigger when closed automatically after async completion', async () => {
    let finishAsync: (() => void) | undefined;

    render(
      <AsyncConfirmHarness
        closeOnResolve
        onResolveReady={(resolve) => {
          finishAsync = resolve;
        }}
      />,
    );

    const trigger = screen.getByRole('button', { name: '清空历史记录' });
    trigger.focus();
    fireEvent.click(trigger);

    const dialog = screen.getByRole('dialog', { name: '确认清空历史记录' });
    const confirmBtn = within(dialog).getByRole('button', { name: '确认清空' });
    confirmBtn.focus();
    fireEvent.click(confirmBtn);

    expect(document.activeElement).toBe(dialog);

    await act(async () => {
      finishAsync?.();
    });

    expect(screen.queryByRole('dialog', { name: '确认清空历史记录' })).not.toBeInTheDocument();
    expect(document.activeElement).toBe(trigger);
  });
});
