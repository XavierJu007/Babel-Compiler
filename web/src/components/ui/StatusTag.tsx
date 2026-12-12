import React from 'react';

export type StatusTone = 'ok' | 'warn' | 'error' | 'info' | 'neutral';

export interface StatusTagProps extends React.HTMLAttributes<HTMLSpanElement> {
  tone?: StatusTone;
  label: string;
}

const TONE_CLASSES: Record<StatusTone, { container: string; dot: string }> = {
  ok: {
    container: 'border-[var(--status-ok-border,var(--border-hairline))] bg-[var(--status-ok-tint)] text-[var(--status-ok)]',
    dot: 'bg-[var(--status-ok)]',
  },
  warn: {
    container: 'border-[var(--border-hairline)] bg-[var(--status-warn-tint)] text-[var(--status-warn)]',
    dot: 'bg-[var(--status-warn)]',
  },
  error: {
    container: 'border-[var(--border-hairline)] bg-[var(--status-error-tint)] text-[var(--status-error)]',
    dot: 'bg-[var(--status-error)]',
  },
  info: {
    container: 'border-[var(--border-hairline)] bg-[var(--status-info-tint)] text-[var(--status-info)]',
    dot: 'bg-[var(--status-info)]',
  },
  neutral: {
    container: 'border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-secondary)]',
    dot: 'bg-[var(--text-muted)]',
  },
};

export default function StatusTag({ tone = 'neutral', label, className = '', ...rest }: StatusTagProps) {
  const styles = TONE_CLASSES[tone];
  return (
    <span
      className={`inline-flex items-center gap-1.5 rounded-[4px] border px-2 py-0.5 text-xs font-medium leading-4 tabular-nums ${styles.container} ${className}`.trim()}
      {...rest}
    >
      <span className={`h-1.5 w-1.5 rounded-[1px] shrink-0 ${styles.dot}`} aria-hidden="true" />
      <span>{label}</span>
    </span>
  );
}
