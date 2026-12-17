import { AlertTriangle, Check, Database, Sparkles } from 'lucide-react';
import type { DomainPack } from '../../api/types';
import StatusTag from '../ui/StatusTag';

export interface DomainPackSelectorProps {
  packs: DomainPack[];
  selectedDomains: string[];
  loading: boolean;
  warning?: string;
  error?: string;
  onToggleDomain: (name: string) => void;
  onRefresh: () => void;
}

function sourceBadge(pack: DomainPack): string {
  if (pack.source === 'builtin' && pack.name !== 'common') return '示例';
  if (pack.source === 'workspace') return '工作区';
  if (pack.source === 'global') return '全局';
  return '内置';
}

export default function DomainPackSelector({
  packs,
  selectedDomains,
  loading,
  warning,
  error,
  onToggleDomain,
  onRefresh,
}: DomainPackSelectorProps) {
  const customPacks = packs.filter((p) => p.name !== 'common');
  const unavailableSelected = selectedDomains.filter(
    (name) => name !== 'common' && !packs.some((p) => p.name === name),
  );

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Database className="h-3.5 w-3.5 text-[var(--text-muted)]" aria-hidden="true" />
          <span className="text-xs font-medium text-[var(--text-secondary)]">领域词包</span>
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            已选 {selectedDomains.length} 项（含公共逻辑）
          </span>
        </div>
        <button
          type="button"
          onClick={onRefresh}
          disabled={loading}
          className="inline-flex min-h-6 items-center rounded-[4px] px-1.5 py-1 font-mono text-xs text-[var(--text-muted)] hover:text-[var(--text-primary)] disabled:opacity-50"
        >
          {loading ? '加载中…' : '刷新词包'}
        </button>
      </div>

      {warning && (
        <div
          role="status"
          className="flex items-start gap-2 border-t border-b border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] px-2.5 py-2 text-xs text-[var(--status-warn)]"
        >
          <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <div className="min-w-0 whitespace-pre-wrap break-words">{warning}</div>
        </div>
      )}

      {error && (
        <div
          role="alert"
          className="flex items-start gap-2 border-t border-b border-[var(--status-error)]/40 bg-[var(--status-error-tint)] px-2.5 py-2 text-xs text-[var(--status-error)]"
        >
          <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <span>{error}</span>
        </div>
      )}

      <div className="flex flex-wrap gap-1.5" role="group" aria-label="领域词包多选">
        <button
          type="button"
          disabled
          aria-pressed="true"
          className="inline-flex items-center gap-1.5 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-2 py-1 text-xs text-[var(--text-secondary)] opacity-80"
        >
          <Check className="h-3 w-3 text-[var(--accent-cyan)]" aria-hidden="true" />
          <span>公共逻辑</span>
          <span className="font-mono text-xs text-[var(--text-muted)]">始终启用</span>
        </button>

        {customPacks.map((pack) => {
          const active = selectedDomains.includes(pack.name);
          return (
            <button
              key={pack.name}
              type="button"
              aria-pressed={active}
              onClick={() => onToggleDomain(pack.name)}
              className={[
                'inline-flex items-center gap-1.5 rounded-[4px] border px-2 py-1 text-xs transition-colors',
                active
                  ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                  : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]',
              ].join(' ')}
            >
              {active && <Sparkles className="h-3 w-3 text-[var(--accent-cyan)]" aria-hidden="true" />}
              <span>{pack.label || pack.name}</span>
              <span className="font-mono text-xs text-[var(--text-muted)]">{sourceBadge(pack)}</span>
            </button>
          );
        })}

        {unavailableSelected.map((name) => (
          <button
            key={name}
            type="button"
            aria-pressed="true"
            onClick={() => onToggleDomain(name)}
            className="inline-flex items-center gap-1.5 rounded-[4px] border border-[var(--status-error)] bg-[var(--status-error-tint)] px-2 py-1 text-xs text-[var(--status-error)]"
          >
            <span>{name}</span>
            <StatusTag tone="error" label="不可用" />
          </button>
        ))}
      </div>

      {unavailableSelected.length > 0 && (
        <p className="m-0 text-xs text-[var(--status-error)]">
          所选领域当前不可用：{unavailableSelected.join('、')}。请恢复领域文件或取消对应选择。
        </p>
      )}
    </div>
  );
}
