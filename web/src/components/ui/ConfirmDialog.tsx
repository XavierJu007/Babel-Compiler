import React, { useEffect, useId, useRef } from 'react';
import { createPortal } from 'react-dom';
import { AlertTriangle, Info, X } from 'lucide-react';
import Button from './Button';

export interface ConfirmDialogProps {
  open: boolean;
  title: string;
  description?: React.ReactNode;
  confirmLabel?: string;
  cancelLabel?: string;
  variant?: 'danger' | 'primary';
  loading?: boolean;
  onConfirm: () => void | Promise<void>;
  onCancel: () => void;
}

/**
 * Portaled architectural confirmation modal (replaces native browser confirm dialogs).
 */
export default function ConfirmDialog({
  open,
  title,
  description,
  confirmLabel = '确认',
  cancelLabel = '取消',
  variant = 'danger',
  loading = false,
  onConfirm,
  onCancel,
}: ConfirmDialogProps) {
  const titleId = useId();
  const descId = useId();
  const dialogRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return undefined;
    const timer = window.setTimeout(() => {
      const cancelBtn = dialogRef.current?.querySelector<HTMLButtonElement>('button[data-dialog-cancel="true"]');
      cancelBtn?.focus();
    }, 0);
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !loading) {
        event.preventDefault();
        onCancel();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => {
      window.clearTimeout(timer);
      window.removeEventListener('keydown', onKeyDown);
    };
  }, [open, loading, onCancel]);

  if (!open) return null;

  const isDanger = variant === 'danger';

  const content = (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4"
      onClick={() => {
        if (!loading) onCancel();
      }}
    >
      <div
        ref={dialogRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        aria-describedby={description ? descId : undefined}
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-md overflow-hidden rounded-[6px] border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-[var(--shadow-popover)]"
      >
        <div className="flex items-start justify-between gap-3 border-b border-[var(--border-hairline)] px-4 py-3">
          <div className="flex items-start gap-2.5 min-w-0">
            <span
              className={[
                'mt-0.5 inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[4px] border border-[var(--border-hairline)]',
                isDanger
                  ? 'bg-[var(--status-error-tint)] text-[var(--status-error)]'
                  : 'bg-[var(--accent-tint)] text-[var(--accent-primary)]',
              ].join(' ')}
              aria-hidden="true"
            >
              {isDanger ? <AlertTriangle className="h-3.5 w-3.5" /> : <Info className="h-3.5 w-3.5" />}
            </span>
            <h2 id={titleId} className="m-0 text-[15px] font-semibold leading-snug text-[var(--text-primary)]">
              {title}
            </h2>
          </div>
          <button
            type="button"
            disabled={loading}
            onClick={onCancel}
            aria-label="关闭确认弹窗"
            className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[4px] border border-transparent text-[var(--text-muted)] hover:border-[var(--border-hairline)] hover:text-[var(--text-primary)] disabled:opacity-50"
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </button>
        </div>

        {description && (
          <div id={descId} className="px-4 py-3 text-[13px] leading-relaxed text-[var(--text-secondary)]">
            {description}
          </div>
        )}

        <div className="flex items-center justify-end gap-2 border-t border-[var(--border-subtle)] bg-[var(--bg-surface-2)] px-4 py-2.5">
          <Button data-dialog-cancel="true" variant="secondary" size="sm" disabled={loading} onClick={onCancel}>
            {cancelLabel}
          </Button>
          <Button variant={variant} size="sm" loading={loading} onClick={() => void onConfirm()}>
            {confirmLabel}
          </Button>
        </div>
      </div>
    </div>
  );

  return typeof document !== 'undefined' && document.body ? createPortal(content, document.body) : content;
}
