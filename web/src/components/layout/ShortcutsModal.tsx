import { useRef } from 'react';
import { createPortal } from 'react-dom';
import { Keyboard, X } from 'lucide-react';
import Button from '../ui/Button';
import { useDialogA11y } from '../ui/useDialogA11y';

export interface ShortcutsModalProps {
  open: boolean;
  onClose: () => void;
}

interface ShortcutRow {
  keys: string[];
  description: string;
}

interface ShortcutGroup {
  title: string;
  items: ShortcutRow[];
}

const SHORTCUT_GROUPS: ShortcutGroup[] = [
  {
    title: '全局导航与面板',
    items: [
      { keys: ['⌘ / Ctrl', 'K'], description: '打开或关闭命令面板' },
      { keys: ['?'], description: '打开或关闭快捷键参考' },
      { keys: ['['], description: '收起或展开左侧工作区导航栏' },
      { keys: ['Esc'], description: '关闭当前弹窗、抽屉或命令面板' },
    ],
  },
  {
    title: '键盘焦点导航',
    items: [
      { keys: ['↑', '↓'], description: '在左侧导航栏切换工作区视图' },
      { keys: ['←', '→'], description: '在横向标签栏切换接入方式或趋势视图' },
      { keys: ['Home', 'End'], description: '跳至当前导航栏的首项或末项' },
    ],
  },
  {
    title: '实时请求与历史列表',
    items: [
      { keys: ['↑', '↓'], description: '在实时请求流与历史审计列表中上下移动行焦点' },
      { keys: ['Enter'], description: '打开当前焦点行的请求详情检查器' },
      { keys: ['←', '→'], description: '在按请求聚合视图中展开或收起同请求文本块' },
    ],
  },
  {
    title: '提示词编译台',
    items: [
      { keys: ['⌘ / Ctrl', '↵'], description: '立即触发编译（或停止进行中的流式编译）' },
    ],
  },
];

/**
 * Portaled keyboard shortcut reference modal triggered by `?`, rail button, or CommandPalette.
 */
export default function ShortcutsModal({ open, onClose }: ShortcutsModalProps) {
  const dialogRef = useRef<HTMLDivElement>(null);

  useDialogA11y({
    open,
    containerRef: dialogRef,
    onClose,
  });

  if (!open) return null;

  const content = (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4" onClick={onClose}>
      <div
        ref={dialogRef}
        role="dialog"
        aria-modal="true"
        aria-label="快捷键参考"
        onClick={(e) => e.stopPropagation()}
        className="w-full max-w-lg overflow-hidden rounded-[6px] border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-[var(--shadow-popover)]"
      >
        <div className="flex items-center justify-between border-b border-[var(--border-hairline)] px-4 py-3">
          <div className="flex items-center gap-2.5">
            <span className="inline-flex h-6 w-6 items-center justify-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--accent-fg)]">
              <Keyboard className="h-3.5 w-3.5" aria-hidden="true" />
            </span>
            <div>
              <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">快捷键参考</h2>
              <p className="m-0 text-xs text-[var(--text-muted)]">在任意非输入焦点处按 ? 可快速唤起</p>
            </div>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭快捷键参考"
            className="inline-flex h-7 w-7 items-center justify-center rounded-[4px] border border-transparent text-[var(--text-muted)] hover:border-[var(--border-hairline)] hover:text-[var(--text-primary)]"
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </button>
        </div>

        <div className="max-h-[70vh] divide-y divide-[var(--border-hairline)] overflow-y-auto px-4 py-2">
          {SHORTCUT_GROUPS.map((group) => (
            <section key={group.title} className="py-3 first:pt-2 last:pb-2">
              <h3 className="m-0 mb-2 font-mono text-xs font-medium text-[var(--text-muted)]">{group.title}</h3>
              <div className="space-y-2">
                {group.items.map((item) => (
                  <div key={item.description} className="flex items-center justify-between gap-4 text-xs">
                    <span className="text-[var(--text-secondary)]">{item.description}</span>
                    <span className="inline-flex shrink-0 items-center gap-1">
                      {item.keys.map((keyLabel) => (
                        <kbd
                          key={keyLabel}
                          className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-primary)]"
                        >
                          {keyLabel}
                        </kbd>
                      ))}
                    </span>
                  </div>
                ))}
              </div>
            </section>
          ))}
        </div>

        <div className="flex justify-end border-t border-[var(--border-subtle)] bg-[var(--bg-surface-2)] px-4 py-2.5">
          <Button variant="primary" size="sm" onClick={onClose}>
            完成
          </Button>
        </div>
      </div>
    </div>
  );

  return typeof document !== 'undefined' && document.body ? createPortal(content, document.body) : content;
}
