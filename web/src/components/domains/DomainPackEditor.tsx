import React, { useRef } from 'react';
import { Copy, Plus, Save, Trash2 } from 'lucide-react';
import type { DomainEntry, DomainPack, DomainSymbol } from '../../api/types';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';

export type DomainScope = 'global' | 'workspace';

export interface DomainPackEditorProps {
  draft: DomainPack;
  editingOriginName: string;
  originSource?: string;
  scope: DomainScope;
  entryIndex: number;
  dirty: boolean;
  busy: boolean;
  isCopy: boolean;
  publicSymbols: DomainSymbol[];
  canDeleteOverlay: boolean;
  onScopeChange: (scope: DomainScope) => void;
  onEntryIndexChange: (index: number) => void;
  onUpdateDraft: (updater: (prev: DomainPack) => DomainPack) => void;
  onAddEntry: () => void;
  onDeleteEntry: () => void;
  onCopyPack: () => void;
  onSavePack: () => void;
  onDeletePack: () => void;
}

function linesToArray(raw: string): string[] {
  return raw
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean);
}

function arrayToLines(arr?: string[]): string {
  return Array.isArray(arr) ? arr.join('\n') : '';
}

export default function DomainPackEditor({
  draft,
  editingOriginName,
  originSource,
  scope,
  entryIndex,
  dirty,
  busy,
  isCopy,
  publicSymbols,
  canDeleteOverlay,
  onScopeChange,
  onEntryIndexChange,
  onUpdateDraft,
  onAddEntry,
  onDeleteEntry,
  onCopyPack,
  onSavePack,
  onDeletePack,
}: DomainPackEditorProps) {
  const safeIndex = Math.min(Math.max(0, entryIndex), Math.max(0, draft.entries.length - 1));
  const currentEntry: DomainEntry | undefined = draft.entries[safeIndex];
  const entryTabRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const handleEntryTabKeyDown = (event: React.KeyboardEvent<HTMLButtonElement>, index: number) => {
    const count = draft.entries.length;
    if (!count || busy) return;
    let nextIndex: number | null = null;
    if (event.key === 'ArrowRight') {
      nextIndex = (index + 1) % count;
    } else if (event.key === 'ArrowLeft') {
      nextIndex = (index - 1 + count) % count;
    } else if (event.key === 'Home') {
      nextIndex = 0;
    } else if (event.key === 'End') {
      nextIndex = count - 1;
    }
    if (nextIndex === null) return;
    event.preventDefault();
    onEntryIndexChange(nextIndex);
    entryTabRefs.current[nextIndex]?.focus();
  };

  const updateCurrentEntry = (patch: Partial<DomainEntry>) => {
    onUpdateDraft((prev) => ({
      ...prev,
      entries: prev.entries.map((item, idx) => (idx === safeIndex ? { ...item, ...patch } : item)),
    }));
  };

  const sourceHint = isCopy
    ? '副本草稿（尚未保存）'
    : !editingOriginName
      ? '新建领域（尚未保存）'
      : originSource === 'workspace'
        ? '工作区覆盖'
        : originSource === 'global'
          ? '全局覆盖'
          : '内置词典（保存后生成对应作用域覆盖）';

  const deleteBtnLabel = canDeleteOverlay
    ? `删除${scope === 'workspace' ? '工作区' : '全局'}覆盖`
    : originSource === 'builtin'
      ? '内置领域不可删除'
      : '此作用域无覆盖';

  return (
    <div className="babel-hairline-panel min-w-0 flex-1 space-y-4 p-4">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] pb-3">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">
            {draft.label || draft.name || '未命名领域'}
          </h2>
          <StatusTag tone={dirty ? 'warn' : 'neutral'} label={dirty ? '未保存修改' : sourceHint} />
        </div>
        <div className="flex items-center gap-2">
          <Button size="sm" variant="secondary" disabled={busy} onClick={onCopyPack}>
            <Copy className="h-3.5 w-3.5" aria-hidden="true" />
            <span>复制为新词典</span>
          </Button>
        </div>
      </div>

      {/* Pack metadata */}
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">领域标识 (name)</span>
          <input
            type="text"
            aria-label="领域标识"
            maxLength={64}
            disabled={busy}
            value={draft.name}
            onChange={(e) => onUpdateDraft((prev) => ({ ...prev, name: e.target.value }))}
            placeholder="例如 application-security"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">显示名称 (label)</span>
          <input
            type="text"
            aria-label="显示名称"
            maxLength={120}
            disabled={busy}
            value={draft.label}
            onChange={(e) => onUpdateDraft((prev) => ({ ...prev, label: e.target.value }))}
            placeholder="例如 应用安全"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 text-xs text-[var(--text-primary)]"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">版本 (version)</span>
          <input
            type="number"
            aria-label="词典版本"
            min={1}
            step={1}
            disabled={busy}
            value={draft.version}
            onChange={(e) =>
              onUpdateDraft((prev) => ({
                ...prev,
                version: Math.max(1, Number.parseInt(e.target.value || '1', 10) || 1),
              }))
            }
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)] tabular-nums"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-xs font-medium text-[var(--text-muted)]">保存作用域</span>
          <select
            aria-label="保存作用域"
            disabled={busy}
            value={scope}
            onChange={(e) => onScopeChange(e.target.value as DomainScope)}
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
          >
            <option value="global">全局覆盖 (~/.babel_domains)</option>
            <option value="workspace">工作区覆盖 (domains/)</option>
          </select>
        </label>
      </div>

      {/* Entry tabs */}
      <div className="space-y-2 border-t border-[var(--border-subtle)] pt-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-xs font-semibold text-[var(--text-secondary)] tabular-nums">
            词条工作区 ({draft.entries.length})
          </span>
          <div className="flex items-center gap-2">
            <Button size="sm" variant="secondary" disabled={busy} onClick={onAddEntry}>
              <Plus className="h-3.5 w-3.5" aria-hidden="true" />
              <span>新增词条</span>
            </Button>
            <Button
              size="sm"
              variant="danger"
              disabled={busy || draft.entries.length <= 1}
              onClick={onDeleteEntry}
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              <span>删除当前词条</span>
            </Button>
          </div>
        </div>

        <div className="flex min-w-0 flex-wrap gap-1.5" role="tablist" aria-label="领域词条切换">
          {draft.entries.map((entry, idx) => {
            const active = idx === safeIndex;
            const entryLabel = entry.canonical || entry.id || `词条 ${idx + 1}`;
            return (
              <button
                key={`${entry.id}-${idx}`}
                ref={(el) => {
                  entryTabRefs.current[idx] = el;
                }}
                type="button"
                role="tab"
                aria-selected={active}
                tabIndex={active ? 0 : -1}
                disabled={busy}
                title={entryLabel}
                onClick={() => onEntryIndexChange(idx)}
                onKeyDown={(event) => handleEntryTabKeyDown(event, idx)}
                className={[
                  'max-w-full truncate rounded-[4px] border px-2.5 py-1 font-mono text-xs transition-colors',
                  active
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                    : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-secondary)] hover:border-[var(--border-strong)]',
                ].join(' ')}
              >
                {entryLabel}
              </button>
            );
          })}
        </div>
      </div>

      {/* Entry CRUD form */}
      {currentEntry && (
        <div className="space-y-3 border-t border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">词条标识 (id)</span>
              <input
                type="text"
                aria-label="词条标识"
                disabled={busy}
                value={currentEntry.id}
                onChange={(e) => updateCurrentEntry({ id: e.target.value })}
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
              />
            </label>

            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">
                标准术语 / 规范表达 (canonical)
              </span>
              <input
                type="text"
                aria-label="标准术语"
                disabled={busy}
                value={currentEntry.canonical}
                onChange={(e) => updateCurrentEntry({ canonical: e.target.value })}
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 text-xs text-[var(--text-primary)]"
              />
            </label>
          </div>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">
                同义表达 / 别名 (aliases，每行一项)
              </span>
              <textarea
                aria-label="同义表达"
                rows={2}
                disabled={busy}
                value={arrayToLines(currentEntry.aliases)}
                onChange={(e) => updateCurrentEntry({ aliases: linesToArray(e.target.value) })}
                className="w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 font-mono text-xs text-[var(--text-primary)]"
              />
            </label>

            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">
                触发关键词 (triggers，每行一项)
              </span>
              <textarea
                aria-label="触发关键词"
                rows={2}
                disabled={busy}
                value={arrayToLines(currentEntry.triggers)}
                onChange={(e) => updateCurrentEntry({ triggers: linesToArray(e.target.value) })}
                className="w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 font-mono text-xs text-[var(--text-primary)]"
              />
            </label>
          </div>

          <label className="block space-y-1">
            <span className="text-xs font-medium text-[var(--text-muted)]">
              适用条件 / 约束前提 (condition / use_when，必填，每行一项)
            </span>
            <textarea
              aria-label="适用条件"
              rows={2}
              disabled={busy}
              value={arrayToLines(currentEntry.use_when)}
              onChange={(e) => updateCurrentEntry({ use_when: linesToArray(e.target.value) })}
              placeholder="何时可采用该术语；何时必须保留原文"
              className="w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 text-xs text-[var(--text-primary)]"
            />
          </label>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">
                必须保留原样 (preserve，每行一项)
              </span>
              <textarea
                aria-label="必须保留"
                rows={2}
                disabled={busy}
                value={arrayToLines(currentEntry.preserve)}
                onChange={(e) => updateCurrentEntry({ preserve: linesToArray(e.target.value) })}
                className="w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 font-mono text-xs text-[var(--text-primary)]"
              />
            </label>

            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-muted)]">
                不可合并概念 (do_not_merge_with，每行一项)
              </span>
              <textarea
                aria-label="不可合并概念"
                rows={2}
                disabled={busy}
                value={arrayToLines(currentEntry.do_not_merge_with)}
                onChange={(e) => updateCurrentEntry({ do_not_merge_with: linesToArray(e.target.value) })}
                className="w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 font-mono text-xs text-[var(--text-primary)]"
              />
            </label>
          </div>

          {/* Public symbols */}
          <div className="space-y-2 border-t border-[var(--border-subtle)] pt-2">
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs font-medium text-[var(--text-muted)]">公共符号引用</span>
              <Button
                size="sm"
                variant="ghost"
                disabled={busy || (currentEntry.symbols?.length ?? 0) >= 16}
                onClick={() =>
                  updateCurrentEntry({
                    symbols: [...(currentEntry.symbols ?? []), { symbol: '', meaning: '' }],
                  })
                }
              >
                <Plus className="h-3 w-3" aria-hidden="true" />
                <span>添加符号</span>
              </Button>
            </div>

            {(currentEntry.symbols ?? []).map((sym, sIdx) => (
              <div key={sIdx} className="grid grid-cols-1 gap-2 sm:grid-cols-[140px_1fr_auto]">
                <select
                  aria-label={`符号 ${sIdx + 1}`}
                  disabled={busy}
                  value={sym.symbol}
                  onChange={(e) => {
                    const matched = publicSymbols.find((item) => item.symbol === e.target.value);
                    const next = [...(currentEntry.symbols ?? [])];
                    next[sIdx] = {
                      symbol: matched?.symbol ?? '',
                      meaning: matched?.meaning ?? '',
                    };
                    updateCurrentEntry({ symbols: next });
                  }}
                  className="h-8 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 font-mono text-xs text-[var(--text-primary)]"
                >
                  <option value="">选择公共符号</option>
                  {publicSymbols.map((item) => (
                    <option key={item.symbol} value={item.symbol}>
                      {item.symbol}
                    </option>
                  ))}
                </select>
                <input
                  type="text"
                  readOnly
                  aria-label={`符号 ${sIdx + 1} 标准含义`}
                  value={sym.meaning}
                  placeholder="标准含义只读"
                  className="h-8 rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-surface-2)] px-2.5 text-xs text-[var(--text-secondary)]"
                />
                <Button
                  size="sm"
                  variant="danger"
                  disabled={busy}
                  onClick={() => {
                    const next = (currentEntry.symbols ?? []).filter((_, idx) => idx !== sIdx);
                    updateCurrentEntry({ symbols: next });
                  }}
                >
                  移除
                </Button>
              </div>
            ))}
          </div>

          {/* Examples CRUD */}
          <div className="space-y-2 border-t border-[var(--border-subtle)] pt-2">
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs font-medium text-[var(--text-muted)]">输入 → 输出示例</span>
              <Button
                size="sm"
                variant="ghost"
                disabled={busy || (currentEntry.examples?.length ?? 0) >= 4}
                onClick={() =>
                  updateCurrentEntry({
                    examples: [...(currentEntry.examples ?? []), { input: '', output: '' }],
                  })
                }
              >
                <Plus className="h-3 w-3" aria-hidden="true" />
                <span>添加示例</span>
              </Button>
            </div>

            {(currentEntry.examples ?? []).length === 0 ? (
              <p className="m-0 text-xs text-[var(--text-faint)]">
                暂无示例。示例应保持语义等价，不补写原文未出现的约束。
              </p>
            ) : (
              <div className="space-y-2">
                {(currentEntry.examples ?? []).map((ex, exIdx) => (
                  <div
                    key={exIdx}
                    className="grid grid-cols-1 gap-2 border-t border-[var(--border-subtle)] pt-2 sm:grid-cols-[1fr_1fr_auto]"
                  >
                    <input
                      type="text"
                      aria-label={`示例 ${exIdx + 1} 输入`}
                      disabled={busy}
                      value={ex.input}
                      placeholder="输入原文"
                      onChange={(e) => {
                        const next = [...(currentEntry.examples ?? [])];
                        next[exIdx] = { ...next[exIdx], input: e.target.value };
                        updateCurrentEntry({ examples: next });
                      }}
                      className="h-8 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
                    />
                    <input
                      type="text"
                      aria-label={`示例 ${exIdx + 1} 输出`}
                      disabled={busy}
                      value={ex.output}
                      placeholder="等价输出"
                      onChange={(e) => {
                        const next = [...(currentEntry.examples ?? [])];
                        next[exIdx] = { ...next[exIdx], output: e.target.value };
                        updateCurrentEntry({ examples: next });
                      }}
                      className="h-8 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
                    />
                    <Button
                      size="sm"
                      variant="danger"
                      disabled={busy}
                      onClick={() => {
                        const next = (currentEntry.examples ?? []).filter((_, idx) => idx !== exIdx);
                        updateCurrentEntry({ examples: next });
                      }}
                    >
                      移除示例
                    </Button>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}

      <details className="border-t border-[var(--border-subtle)] pt-3">
        <summary className="min-h-[28px] py-1.5 text-xs font-medium text-[var(--text-secondary)]">高级：预览完整 JSON</summary>
        <pre className="m-0 mt-2 max-h-56 overflow-auto rounded-[4px] bg-[var(--bg-inset)] p-2.5 font-mono text-xs text-[var(--text-secondary)] whitespace-pre-wrap break-words">
          {JSON.stringify(
            {
              schema_version: draft.schema_version || 1,
              name: draft.name.trim(),
              label: draft.label.trim(),
              version: draft.version,
              entries: draft.entries,
            },
            null,
            2,
          )}
        </pre>
      </details>

      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-hairline)] pt-3">
        <Button size="sm" variant="danger" disabled={busy || !canDeleteOverlay} onClick={onDeletePack}>
          <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
          <span>{deleteBtnLabel}</span>
        </Button>

        <div className="flex items-center gap-2">
          <span className="hidden sm:inline font-mono text-xs text-[var(--text-faint)]">⌘/Ctrl+S</span>
          <Button size="sm" variant="primary" loading={busy} disabled={busy} onClick={onSavePack}>
            <Save className="h-3.5 w-3.5" aria-hidden="true" />
            <span>保存并加载领域</span>
          </Button>
        </div>
      </div>
    </div>
  );
}
