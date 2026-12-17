import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { X } from 'lucide-react';
import type { StatusTone } from './StatusTag';

export type ToastTone = StatusTone;

export interface ToastInput {
  id?: string;
  title: string;
  description?: string;
  tone?: ToastTone;
  durationMs?: number;
}

export interface ToastItem {
  id: string;
  title: string;
  description?: string;
  tone: ToastTone;
  durationMs: number;
}

export interface ToastContextValue {
  toasts: ToastItem[];
  pushToast: (toast: ToastInput) => string;
  dismissToast: (id: string) => void;
  clearToasts: () => void;
}

const DEFAULT_DURATION_MS = 4000;

const TONE_STYLES: Record<ToastTone, { border: string; dot: string }> = {
  ok: { border: 'border-[var(--status-ok-border,var(--border-strong))]', dot: 'bg-[var(--status-ok)]' },
  local: { border: 'border-[var(--status-local)]', dot: 'bg-[var(--status-local)]' },
  cache: { border: 'border-[var(--status-cache)]', dot: 'bg-[var(--status-cache)]' },
  warn: { border: 'border-[var(--status-warn)]', dot: 'bg-[var(--status-warn)]' },
  degraded: { border: 'border-[var(--status-degraded)]', dot: 'bg-[var(--status-degraded)]' },
  error: { border: 'border-[var(--status-error)]', dot: 'bg-[var(--status-error)]' },
  info: { border: 'border-[var(--accent-primary)]', dot: 'bg-[var(--status-info)]' },
  neutral: { border: 'border-[var(--border-strong)]', dot: 'bg-[var(--text-muted)]' },
};

const NOOP_CONTEXT: ToastContextValue = {
  toasts: [],
  pushToast: (input) => input.id ?? 'noop-toast',
  dismissToast: () => {},
  clearToasts: () => {},
};

const ToastContext = createContext<ToastContextValue>(NOOP_CONTEXT);

let toastSeq = 0;

/**
 * Provides a portaled bottom-right status toast queue for operational feedback.
 */
export function ToastProvider({ children }: { children: React.ReactNode }) {
  const [toasts, setToasts] = useState<ToastItem[]>([]);
  const timersRef = useRef<Map<string, number>>(new Map());

  const clearTimer = useCallback((id: string) => {
    const timer = timersRef.current.get(id);
    if (timer !== undefined) {
      window.clearTimeout(timer);
      timersRef.current.delete(id);
    }
  }, []);

  const dismissToast = useCallback(
    (id: string) => {
      clearTimer(id);
      setToasts((prev) => prev.filter((item) => item.id !== id));
    },
    [clearTimer],
  );

  const clearToasts = useCallback(() => {
    for (const timer of timersRef.current.values()) {
      window.clearTimeout(timer);
    }
    timersRef.current.clear();
    setToasts([]);
  }, []);

  const pushToast = useCallback(
    (input: ToastInput) => {
      const id = input.id ?? `babel-toast-${++toastSeq}`;
      const durationMs = input.durationMs ?? DEFAULT_DURATION_MS;
      const item: ToastItem = {
        id,
        title: input.title,
        description: input.description,
        tone: input.tone ?? 'info',
        durationMs,
      };

      clearTimer(id);
      setToasts((prev) => [...prev.filter((existing) => existing.id !== id).slice(-4), item]);

      if (durationMs > 0 && typeof window !== 'undefined') {
        const timer = window.setTimeout(() => {
          timersRef.current.delete(id);
          setToasts((prev) => prev.filter((t) => t.id !== id));
        }, durationMs);
        timersRef.current.set(id, timer);
      }

      return id;
    },
    [clearTimer],
  );

  useEffect(() => {
    return () => {
      for (const timer of timersRef.current.values()) {
        window.clearTimeout(timer);
      }
      timersRef.current.clear();
    };
  }, []);

  const value = useMemo<ToastContextValue>(
    () => ({ toasts, pushToast, dismissToast, clearToasts }),
    [toasts, pushToast, dismissToast, clearToasts],
  );

  const stack =
    toasts.length > 0 ? (
      <div
        aria-label="状态通知队列"
        className="pointer-events-none fixed right-4 bottom-4 z-[60] flex w-[calc(100vw-2rem)] max-w-sm flex-col gap-2"
      >
        {toasts.length > 1 && (
          <div className="pointer-events-auto flex justify-end">
            <button
              type="button"
              onClick={clearToasts}
              className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 py-0.5 font-mono text-xs text-[var(--text-muted)] shadow-[var(--shadow-popover)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]"
            >
              清空全部 ({toasts.length})
            </button>
          </div>
        )}
        {toasts.map((item) => {
          const style = TONE_STYLES[item.tone];
          return (
            <div
              key={item.id}
              role="status"
              aria-live="polite"
              className={`pointer-events-auto flex items-start gap-2.5 rounded-[6px] border ${style.border} bg-[var(--bg-surface)] px-3 py-2.5 shadow-[var(--shadow-popover)]`}
            >
              <span
                className={`mt-1.5 h-1.5 w-1.5 shrink-0 rounded-[1px] ${style.dot}`}
                aria-hidden="true"
              />
              <div className="min-w-0 flex-1">
                <div className="text-xs font-medium leading-4 text-[var(--text-primary)]">{item.title}</div>
                {item.description && (
                  <div className="mt-1 text-xs leading-relaxed text-[var(--text-secondary)]">{item.description}</div>
                )}
              </div>
              <button
                type="button"
                onClick={() => dismissToast(item.id)}
                aria-label="关闭通知"
                className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[4px] border border-transparent text-[var(--text-muted)] hover:border-[var(--border-hairline)] hover:text-[var(--text-primary)]"
              >
                <X className="h-3.5 w-3.5" aria-hidden="true" />
              </button>
            </div>
          );
        })}
      </div>
    ) : null;

  return (
    <ToastContext.Provider value={value}>
      {children}
      {stack && (typeof document !== 'undefined' && document.body ? createPortal(stack, document.body) : stack)}
    </ToastContext.Provider>
  );
}

export function useToast(): ToastContextValue {
  return useContext(ToastContext);
}

export default ToastProvider;
