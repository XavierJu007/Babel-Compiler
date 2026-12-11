import React from 'react';

export interface EmptyStateProps {
  title: string;
  description: string;
  icon?: React.ReactNode;
  action?: React.ReactNode;
  className?: string;
}

export default function EmptyState({ title, description, icon, action, className = '' }: EmptyStateProps) {
  return (
    <div
      className={`flex flex-col items-center justify-center rounded-[6px] border border-dashed border-[var(--border-strong)] bg-[var(--bg-inset)] px-6 py-10 text-center ${className}`.trim()}
    >
      {icon && <div className="mb-3 text-[var(--text-muted)]">{icon}</div>}
      <h3 className="m-0 text-sm font-semibold text-[var(--text-primary)]">{title}</h3>
      <p className="mt-1.5 max-w-md text-[13px] text-[var(--text-muted)]">{description}</p>
      {action && <div className="mt-4">{action}</div>}
    </div>
  );
}
