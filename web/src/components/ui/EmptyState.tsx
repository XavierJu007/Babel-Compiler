import React from 'react';

export interface EmptyStateProps {
  title: string;
  description: string;
  icon?: React.ReactNode;
  action?: React.ReactNode;
  variant?: 'plain' | 'panel';
  headingAs?: 'h2' | 'h3';
  className?: string;
}

export default function EmptyState({
  title,
  description,
  icon,
  action,
  variant = 'plain',
  headingAs = 'h2',
  className = '',
}: EmptyStateProps) {
  const surfaceClass =
    variant === 'panel'
      ? 'babel-hairline-panel'
      : 'bg-[var(--bg-inset)]/50';
  return (
    <div
      className={`flex flex-col items-center justify-center px-6 py-10 text-center ${surfaceClass} ${className}`.trim()}
    >
      {icon && <div className="mb-3 text-[var(--text-muted)]">{icon}</div>}
      {headingAs === 'h3' ? (
        <h3 className="m-0 text-sm font-semibold text-[var(--text-primary)]">{title}</h3>
      ) : (
        <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">{title}</h2>
      )}
      <p className="mt-1.5 max-w-md text-[13px] text-[var(--text-muted)]">{description}</p>
      {action && <div className="mt-4">{action}</div>}
    </div>
  );
}
