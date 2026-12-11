export interface SkeletonProps {
  className?: string;
  lines?: number;
}

export default function Skeleton({ className = '', lines = 1 }: SkeletonProps) {
  if (lines <= 1) {
    return (
      <div
        aria-hidden="true"
        className={`h-4 animate-pulse rounded-[4px] bg-[var(--bg-surface-2)] border border-[var(--border-subtle)] ${className}`.trim()}
      />
    );
  }
  return (
    <div className={`space-y-2 ${className}`.trim()} aria-hidden="true">
      {Array.from({ length: lines }).map((_, idx) => (
        <div
          key={idx}
          className="h-3.5 animate-pulse rounded-[4px] bg-[var(--bg-surface-2)] border border-[var(--border-subtle)]"
          style={{ width: idx === lines - 1 ? '68%' : '100%' }}
        />
      ))}
    </div>
  );
}
