import { AlertTriangle } from 'lucide-react';
import type { PersistenceHealth, PersistenceStoreHealth } from '../../api/types';
import { useRuntime } from '../../runtime/RuntimeContext';

export interface PersistenceHealthBannerProps {
  persistenceHealth?: PersistenceHealth | null;
}

const STORE_LABELS: Record<string, string> = {
  ledger: '成本账本',
  savings: '节省历史',
  audit_history: '审计历史',
};

function formatStoreLabel(key: string): string {
  return STORE_LABELS[key] ?? key;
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
  const failedReads = Number(ph.failed_reads ?? 0);
  const failedWrites = Number(ph.failed_writes ?? 0);
  const failingStores: Array<[string, PersistenceStoreHealth]> = Object.entries(ph.stores ?? {}).filter(
    ([, st]) => Boolean(st) && (st.status !== 'ok' || Boolean(st.load_error) || Boolean(st.write_error)),
  );
  const hasReadError =
    Boolean(ph.load_error) || failedReads > 0 || failingStores.some(([, st]) => Boolean(st.load_error) || st.failed_reads > 0);
  const hasWriteError =
    Boolean(ph.write_error) || failedWrites > 0 || failingStores.some(([, st]) => Boolean(st.write_error) || st.failed_writes > 0);

  const summaryText =
    hasReadError && hasWriteError
      ? '历史读取与写入均出现异常，实时统计仍在运行。'
      : hasReadError
        ? '历史数据加载失败（读取异常），实时统计仍在运行。'
        : '实时统计仍在运行，但最近记录尚未成功保存。';

  return (
    <div
      role={isError ? 'alert' : 'status'}
      aria-live="polite"
      data-testid="persistence-health-banner"
      data-read-error={hasReadError ? 'true' : 'false'}
      data-write-error={hasWriteError ? 'true' : 'false'}
      className={[
        'border-b px-4 py-2 text-xs',
        isError
          ? 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
          : 'border-[var(--status-warn)] bg-[var(--status-warn-tint)] text-[var(--status-warn)]',
      ].join(' ')}
    >
      <div className="mx-auto flex max-w-[1440px] flex-col gap-1.5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <AlertTriangle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            <span className="font-semibold">
              {isError ? '账本持久化异常' : '账本持久化降级'}
            </span>
            <span className="text-[var(--text-primary)]">{summaryText}</span>
          </div>
          <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 font-mono text-xs text-[var(--text-secondary)] tabular-nums">
            <span>上次成功保存：{ph.last_success_at || '尚无记录'}</span>
            {failedReads > 0 && <span>读取失败 {failedReads} 次</span>}
            {failedWrites > 0 && <span>写入失败 {failedWrites} 次</span>}
            {ph.pending_events > 0 && <span>待落盘 {ph.pending_events} 条</span>}
            {ph.load_error && (
              <span
                data-testid="persistence-load-error"
                className="max-w-md truncate text-[var(--text-primary)]"
                title={ph.load_error}
              >
                读取错误：{ph.load_error}
              </span>
            )}
            {ph.write_error && (
              <span
                data-testid="persistence-write-error"
                className="max-w-md truncate text-[var(--text-primary)]"
                title={ph.write_error}
              >
                写入错误：{ph.write_error}
              </span>
            )}
            {!ph.load_error && !ph.write_error && ph.last_error && (
              <span className="max-w-md truncate text-[var(--text-primary)]" title={ph.last_error}>
                原因：{ph.last_error}
              </span>
            )}
          </div>
        </div>

        {failingStores.length > 0 && (
          <div
            data-testid="persistence-store-errors"
            className="flex flex-wrap items-center gap-2 pl-5 font-mono text-[11px] text-[var(--text-secondary)]"
          >
            {failingStores.map(([key, store]) => (
              <span
                key={key}
                data-store-key={key}
                className="inline-flex flex-wrap items-center gap-1.5 rounded-[3px] border border-[var(--border-hairline)] bg-[var(--bg-surface)]/80 px-2 py-0.5"
              >
                <strong className="text-[var(--text-primary)]">{formatStoreLabel(key)}</strong>
                {store.load_error && (
                  <span className="text-[var(--status-warn)]">读取失败: {store.load_error}</span>
                )}
                {store.write_error && (
                  <span className="text-[var(--status-error)]">写入失败: {store.write_error}</span>
                )}
              </span>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
