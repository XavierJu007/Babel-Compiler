import { Plus, Search } from 'lucide-react';
import type { DomainPack } from '../../api/types';
import Button from '../ui/Button';
import Skeleton from '../ui/Skeleton';
import StatusTag from '../ui/StatusTag';

export interface DomainPackRailProps {
  packs: DomainPack[];
  selectedName: string;
  searchQuery: string;
  loading: boolean;
  busy: boolean;
  onSearchChange: (q: string) => void;
  onSelectPack: (name: string) => void;
  onNewPack: () => void;
}

function sourceLabel(pack: DomainPack): { label: string; tone: 'neutral' | 'info' | 'ok' } {
  if (pack.source === 'workspace') return { label: '工作区覆盖', tone: 'ok' };
  if (pack.source === 'global') return { label: '全局覆盖', tone: 'info' };
  if (pack.source === 'builtin' && pack.name !== 'common') return { label: '内置示例', tone: 'neutral' };
  return { label: '内置', tone: 'neutral' };
}

export default function DomainPackRail({
  packs,
  selectedName,
  searchQuery,
  loading,
  busy,
  onSearchChange,
  onSelectPack,
  onNewPack,
}: DomainPackRailProps) {
  const q = searchQuery.trim().toLowerCase();
  const filtered = q
    ? packs.filter(
        (pack) =>
          pack.name.toLowerCase().includes(q) ||
          pack.label.toLowerCase().includes(q) ||
          (pack.source || '').toLowerCase().includes(q),
      )
    : packs;

  return (
    <aside
      aria-label="领域词包列表"
      className="babel-hairline-panel flex w-full shrink-0 flex-col overflow-hidden lg:w-[280px]"
    >
      <div className="flex items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
        <span className="text-xs font-semibold text-[var(--text-primary)]">
          词包目录 <span className="font-mono text-[var(--text-muted)] tabular-nums">({packs.length})</span>
        </span>
        <Button size="sm" variant="secondary" disabled={busy} onClick={onNewPack}>
          <Plus className="h-3.5 w-3.5" aria-hidden="true" />
          <span>新建</span>
        </Button>
      </div>

      <div className="border-b border-[var(--border-subtle)] p-2">
        <div className="relative">
          <Search
            className="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-[var(--text-muted)]"
            aria-hidden="true"
          />
          <input
            type="search"
            aria-label="搜索领域词包"
            value={searchQuery}
            onChange={(e) => onSearchChange(e.target.value)}
            placeholder="过滤名称或标识…"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] pr-2.5 pl-8 text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
          />
        </div>
      </div>

      <div className="flex-1 space-y-1 overflow-y-auto p-2 max-h-[520px]">
        {loading && packs.length === 0 ? (
          <div className="p-2">
            <Skeleton lines={5} />
          </div>
        ) : filtered.length === 0 ? (
          <div className="px-2 py-6 text-center text-xs text-[var(--text-muted)]">未匹配到符合条件的领域词包</div>
        ) : (
          filtered.map((pack) => {
            const active = selectedName === pack.name;
            const meta = sourceLabel(pack);
            return (
              <button
                key={pack.name}
                type="button"
                aria-current={active ? 'true' : undefined}
                disabled={busy}
                onClick={() => onSelectPack(pack.name)}
                className={[
                  'flex w-full flex-col gap-1 rounded-[4px] border px-2.5 py-2 text-left transition-colors',
                  active
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                    : 'border-transparent bg-transparent text-[var(--text-secondary)] hover:border-[var(--border-hairline)] hover:bg-[var(--bg-surface-2)]',
                ].join(' ')}
              >
                <div className="flex w-full items-center justify-between gap-2">
                  <span className="truncate text-xs font-medium text-[var(--text-primary)]">
                    {pack.label || pack.name}
                  </span>
                  <StatusTag tone={meta.tone} label={meta.label} />
                </div>
                <div className="flex items-center justify-between gap-2 font-mono text-[11px] text-[var(--text-muted)] tabular-nums">
                  <span className="truncate">{pack.name}</span>
                  <span>
                    v{pack.version} · {pack.entries.length} 词条
                  </span>
                </div>
              </button>
            );
          })
        )}
      </div>

      <div className="border-t border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-2 text-[11px] leading-relaxed text-[var(--text-muted)]">
        优先级：工作区覆盖 → 全局覆盖 → 内置。删除覆盖后，下层同名领域自动恢复生效。
      </div>
    </aside>
  );
}
