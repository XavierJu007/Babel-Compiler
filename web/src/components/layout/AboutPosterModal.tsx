import { useRef } from 'react';
import { createPortal } from 'react-dom';
import { X } from 'lucide-react';
import type { ResolvedTheme, UpdateCheckStatus } from '../../api/types';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';
import { useDialogA11y } from '../ui/useDialogA11y';

export interface AboutPosterModalProps {
  open: boolean;
  onClose: () => void;
  version?: string;
  updateCheck?: UpdateCheckStatus | null;
  theme: ResolvedTheme;
}

export default function AboutPosterModal({ open, onClose, version, updateCheck, theme }: AboutPosterModalProps) {
  const dialogRef = useRef<HTMLDivElement>(null);

  useDialogA11y({
    open,
    containerRef: dialogRef,
    onClose,
  });

  if (!open) return null;

  const logoSrc = theme === 'light' ? '/assets/babel-logo-light.png' : '/assets/babel-logo-dark.png';
  const hasUpdate = Boolean(updateCheck?.update_available && updateCheck.latest_version?.trim());
  const latestVersion = updateCheck?.latest_version?.trim() || '';

  const content = (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4"
      onClick={onClose}
    >
      <div
        ref={dialogRef}
        role="dialog"
        aria-modal="true"
        aria-label="关于 Babel Compiler"
        onClick={(e) => e.stopPropagation()}
        className="max-h-[90vh] w-full max-w-2xl overflow-y-auto rounded-[6px] border border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-[var(--shadow-popover)]"
      >
        <div className="flex items-center justify-between border-b border-[var(--border-hairline)] px-4 py-3">
          <div className="flex items-center gap-2.5">
            <img src={logoSrc} alt="Babel Compiler Logo" className="h-6 w-6 rounded-[4px] object-contain" />
            <div>
              <div className="flex flex-wrap items-center gap-2">
                <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">
                  Babel Compiler {version ? `· ${version}` : ''}
                </h2>
                {hasUpdate && (
                  <StatusTag
                    tone="info"
                    label={`可升级至 ${latestVersion}`}
                    title={updateCheck?.checked_at ? `缓存检测时间：${updateCheck.checked_at}` : undefined}
                  />
                )}
              </div>
              <p className="m-0 text-xs text-[var(--text-muted)]">
                本地透明提示词编译代理 · 保留原意或原样直通
              </p>
            </div>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="关闭关于弹窗"
            className="inline-flex h-7 w-7 items-center justify-center rounded-[4px] border border-transparent text-[var(--text-muted)] hover:border-[var(--border-hairline)] hover:text-[var(--text-primary)]"
          >
            <X className="h-4 w-4" aria-hidden="true" />
          </button>
        </div>

        <div className="grid grid-cols-1 gap-4 p-4 md:grid-cols-5">
          <div className="md:col-span-3 overflow-hidden rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)]">
            <img
              src="/assets/babel-poster.png"
              alt="Babel Compiler 海报"
              className="block h-full w-full object-cover"
            />
          </div>
          <div className="flex flex-col justify-between gap-3 md:col-span-2">
            <div className="space-y-2.5 text-xs text-[var(--text-secondary)]">
              <p className="m-0">
                支持 Anthropic Messages、OpenAI Chat / Responses 与 Google Gemini 协议，提供 &lt;1ms 无损压缩与语义等价校验门禁。
              </p>
              {hasUpdate && (
                <div
                  data-testid="about-update-hint"
                  className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--status-info-tint)] px-2.5 py-2 text-xs text-[var(--text-primary)]"
                >
                  <div className="font-medium text-[var(--status-info)]">
                    检测到新版本 {latestVersion}
                  </div>
                  <div className="mt-0.5 font-mono text-xs text-[var(--text-secondary)]">
                    终端运行 <code className="text-[var(--text-primary)]">babel upgrade</code> 更新
                  </div>
                </div>
              )}
              <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-2.5 font-mono text-xs leading-relaxed text-[var(--text-primary)]">
                <div>babel install</div>
                <div>babel wrap -- claude</div>
                <div>babel doctor --json</div>
                <div>babel upgrade</div>
              </div>
              <div className="flex items-center gap-2 pt-1">
                <img
                  src="/assets/babel-logo-dark.png"
                  alt="Dark brand emblem"
                  className="h-7 w-7 rounded-[4px] border border-[var(--border-hairline)] bg-[#070a18] p-0.5 object-contain"
                />
                <img
                  src="/assets/babel-logo-light.png"
                  alt="Light brand emblem"
                  className="h-7 w-7 rounded-[4px] border border-[var(--border-hairline)] bg-[#faf9f5] p-0.5 object-contain"
                />
                <span className="text-xs text-[var(--text-muted)]">双色主题徽标资产</span>
              </div>
            </div>

            <div className="flex justify-end">
              <Button variant="primary" size="sm" onClick={onClose}>
                完成
              </Button>
            </div>
          </div>
        </div>
      </div>
    </div>
  );

  return typeof document !== 'undefined' && document.body ? createPortal(content, document.body) : content;
}
