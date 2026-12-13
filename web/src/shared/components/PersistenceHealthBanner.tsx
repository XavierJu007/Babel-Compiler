import { AlertTriangle } from 'lucide-react';
import type { PersistenceHealth } from '../../api/types';
import { useRuntime } from '../../runtime/RuntimeContext';

export interface PersistenceHealthBannerProps {
  persistenceHealth?: PersistenceHealth | null;
}

export default function PersistenceHealthBanner({
  persistenceHealth: propPersistenceHealth,
}: PersistenceHealthBannerProps) {
  const { isOffline, health } = useRuntime();
  const ph = propPersistenceHealth ?? health?.persistence_health;

  if (isOffline || !ph || !ph.status || ph.status === 'ok') {
    return null;
  }

  const isError = ph.status === 'error';

  return (
    <div
      role={isError ? 'alert' : 'status'}
      aria-live="polite"
      data-testid="persistence-health-banner"
      className={[
        'border-b px-4 py-2 text-xs',
        isError
          ? 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
          : 'border-[var(--status-warn)] bg-[var(--status-warn-tint)] text-[var(--status-warn)]',
      ].join(' ')}
    >
      <div className="mx-auto flex max-w-[1440px] flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <AlertTriangle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span className="font-semibold">
            {isError ? '账本持久化异常' : '账本持久化降级'}
          </span>
          <span className="text-[var(--text-primary)]">
            实时统计仍在运行，但最近记录尚未成功保存。
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 font-mono text-xs text-[var(--text-secondary)] tabular-nums">
          <span>上次成功保存：{ph.last_success_at || '尚无记录'}</span>
          {ph.failed_writes > 0 && <span>失败 {ph.failed_writes} 次</span>}
          {ph.pending_events > 0 && <span>待落盘 {ph.pending_events} 条</span>}
          {ph.last_error && (
            <span className="max-w-md truncate text-[var(--text-primary)]" title={ph.last_error}>
              原因：{ph.last_error}
            </span>
          )}
        </div>
      </div>
    </div>
  );
}
