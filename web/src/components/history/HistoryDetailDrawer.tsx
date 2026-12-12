import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Check, Copy, X } from 'lucide-react';
import { redactDiagnosticText } from '../../api/client';
import type { AuditHistoryEntry } from '../../api/types';
import { copyToClipboard, decisionMeta } from '../proxy/formatters';
import Button from '../ui/Button';
import DiffViewer from '../ui/DiffViewer';
import Skeleton from '../ui/Skeleton';
import StatusTag from '../ui/StatusTag';
import { useToast } from '../ui/ToastProvider';
import { useDialogA11y } from '../ui/useDialogA11y';

export interface HistoryDetailDrawerProps {
  open: boolean;
  loading: boolean;
  error: string | null;
  entry: AuditHistoryEntry | null;
  onClose: () => void;
  onRetry?: () => void;
}

export default function HistoryDetailDrawer({
  open,
  loading,
  error,
  entry,
  onClose,
  onRetry,
}: HistoryDetailDrawerProps) {
  const { pushToast } = useToast();
  const [copied, setCopied] = useState(false);
  const drawerRef = useRef<HTMLElement>(null);
  const copyTimerRef = useRef<number | null>(null);

  useDialogA11y({
    open,
    containerRef: drawerRef,
    onClose,
  });

  useEffect(() => {
    setCopied(false);
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
  }, [entry?.id, open]);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, []);

  if (!open) return null;

  const meta = decisionMeta(entry?.decision);

  const handleCopyDiag = async () => {
    if (!entry) return;
    const payload = redactDiagnosticText(
      JSON.stringify(
        {
          id: entry.id,
          created_at: entry.created_at,
          source: entry.source,
          protocol: entry.protocol,
          role: entry.role,
          decision: entry.decision,
          strategy: entry.strategy || '',
          validation_method: entry.validation_method || '',
          upstream_status: entry.upstream_status ?? null,
          elapsed_ms: entry.elapsed_ms ?? null,
          saved_tokens: entry.saved_tokens ?? null,
          ratio: entry.ratio || '',
          real_billing_ratio: entry.real_billing_ratio || '',
          domains: entry.domains ?? [],
          reason: redactDiagnosticText(entry.reason || ''),
          original: redactDiagnosticText(entry.original || ''),
          compiled: redactDiagnosticText(entry.compiled || ''),
        },
        null,
        2,
      ),
    );
    const ok = await copyToClipboard(payload);
    if (ok) {
      setCopied(true);
      pushToast({ title: `已复制 ${entry.id} 脱敏诊断 JSON`, tone: 'ok' });
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 1800);
    } else {
      pushToast({ title: '复制脱敏诊断失败', tone: 'error' });
    }
  };

  const content = (
    <div
      className="fixed inset-0 z-50 flex justify-end bg-black/55 backdrop-blur-[1px]"
      onClick={onClose}
    >
      <aside
        ref={drawerRef}
        role="dialog"
        aria-modal="true"
        aria-label="历史审计详情"
        onClick={(e) => e.stopPropagation()}
        className="flex h-full w-full max-w-4xl flex-col border-l border-[var(--border-hairline)] bg-[var(--bg-surface)]"
        style={{ boxShadow: 'var(--shadow-popover)' }}
      >
        <div className="flex items-center justify-between gap-3 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-3">
          <div className="flex min-w-0 items-center gap-2.5">
            <h2 className="m-0 truncate text-[15px] font-semibold text-[var(--text-primary)]">
              审计记录详情
            </h2>
            {entry && <StatusTag tone={meta.tone} label={meta.label} />}
            {entry && (
              <span className="truncate font-mono text-xs text-[var(--text-muted)]">{entry.id}</span>
            )}
          </div>
          <div className="flex items-center gap-2">
            {entry && (
              <Button size="sm" variant="secondary" onClick={() => void handleCopyDiag()}>
                {copied ? (
                  <>
                    <Check className="h-3 w-3 text-[var(--status-ok)]" aria-hidden="true" />
                    <span className="text-[var(--status-ok)]">已复制</span>
                  </>
                ) : (
                  <>
                    <Copy className="h-3 w-3" aria-hidden="true" />
                    <span>复制脱敏诊断</span>
                  </>
                )}
              </Button>
            )}
            <Button size="sm" variant="ghost" onClick={onClose} aria-label="关闭详情抽屉">
              <X className="h-4 w-4" aria-hidden="true" />
            </Button>
          </div>
        </div>

        <div className="flex-1 space-y-4 overflow-y-auto p-4">
          {loading ? (
            <Skeleton lines={6} />
          ) : error ? (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--status-error)] bg-[var(--status-error-tint)] px-3 py-2.5 text-xs text-[var(--status-error)]">
              <span>{error}</span>
              {onRetry && (
                <Button size="sm" variant="secondary" onClick={onRetry}>
                  重试
                </Button>
              )}
            </div>
          ) : entry ? (
            <>
              <div className="grid grid-cols-2 gap-2.5 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs tabular-nums sm:grid-cols-4">
                <div>
                  <div className="text-xs text-[var(--text-muted)]">时间</div>
                  <div className="mt-0.5 text-[var(--text-primary)]">
                    {entry.created_at || entry.timestamp || '—'}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">来源 / 协议</div>
                  <div className="mt-0.5 text-[var(--text-primary)]">
                    {entry.source} / {entry.protocol || '—'}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">角色 / 策略</div>
                  <div className="mt-0.5 text-[var(--text-primary)]">
                    {entry.role || '—'} / {entry.strategy || '—'}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">节省 / 延迟</div>
                  <div className="mt-0.5 text-[var(--status-ok)]">
                    {typeof entry.saved_tokens === 'number' ? `${entry.saved_tokens} tok` : '—'}
                    {entry.ratio ? ` (${entry.ratio})` : ''}
                    {typeof entry.elapsed_ms === 'number' ? ` · ${entry.elapsed_ms}ms` : ''}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">校验方式</div>
                  <div className="mt-0.5 text-[var(--text-secondary)]">
                    {entry.validation_method || '—'}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">上游状态 / 实计</div>
                  <div className="mt-0.5 text-[var(--text-secondary)]">
                    {entry.upstream_status ? `HTTP ${entry.upstream_status}` : '—'}
                    {entry.real_billing_ratio ? ` · ${entry.real_billing_ratio}` : ''}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">缓存 / 脱敏</div>
                  <div className="mt-0.5 text-[var(--text-secondary)]">
                    {entry.cache_hit ? '命中' : '未命中'} · {entry.redacted ? '已脱敏' : '原文'}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">领域包</div>
                  <div className="mt-0.5 truncate text-[var(--text-secondary)]">
                    {entry.domains && entry.domains.length > 0 ? entry.domains.join(', ') : '—'}
                  </div>
                </div>
              </div>

              {entry.reason && (
                <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2 text-xs text-[var(--text-secondary)]">
                  <span className="font-mono text-[var(--text-muted)]">原因：</span>
                  {entry.reason}
                </div>
              )}

              {entry.body_evicted && !entry.original && !entry.compiled ? (
                <div className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-3 text-xs text-[var(--text-muted)]">
                  该记录正文已超出审计存储保留体积并被淘汰（原文 {entry.original_chars ?? 0} 字符 / 编译{' '}
                  {entry.compiled_chars ?? 0} 字符）。
                </div>
              ) : (
                <DiffViewer
                  original={entry.original || ''}
                  compiled={entry.compiled || ''}
                  originalLabel={`原文 (${entry.original_chars ?? (entry.original || '').length} 字符)`}
                  compiledLabel={`编译结果 (${entry.compiled_chars ?? (entry.compiled || '').length} 字符)`}
                />
              )}
            </>
          ) : null}
        </div>
      </aside>
    </div>
  );

  return typeof document !== 'undefined' && document.body ? createPortal(content, document.body) : content;
}
