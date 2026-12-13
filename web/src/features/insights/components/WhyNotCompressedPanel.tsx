import { HelpCircle } from 'lucide-react';
import type { WhyNotCompressedItem } from '../../../api/types';
import EmptyState from '../../../components/ui/EmptyState';
import StatusTag, { type StatusTone } from '../../../components/ui/StatusTag';
import { explainReason } from '../../../shared/formatting/reasons';
import { formatCompactTokens } from '../../../shared/formatting/tokens';

function barToneClass(tone: StatusTone): string {
  switch (tone) {
    case 'error':
      return 'bg-[var(--status-error)]';
    case 'warn':
      return 'bg-[var(--status-warn)]';
    case 'degraded':
      return 'bg-[var(--status-degraded)]';
    case 'cache':
      return 'bg-[var(--status-cache)]';
    default:
      return 'bg-[var(--accent-primary)]';
  }
}

export interface WhyNotCompressedPanelProps {
  items?: WhyNotCompressedItem[];
}

export default function WhyNotCompressedPanel({ items = [] }: WhyNotCompressedPanelProps) {
  const sorted = [...items].sort((a, b) => b.count - a.count);
  const maxShare = sorted.reduce((acc, item) => Math.max(acc, item.share_pct || 0), 0);

  return (
    <section
      aria-label="未压缩原因分布"
      data-testid="why-not-compressed-panel"
      className="babel-hairline-panel overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex items-center gap-2">
          <HelpCircle className="h-4 w-4 text-[var(--accent-cyan)]" aria-hidden="true" />
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">未压缩原因分布</h2>
        </div>
        <span className="text-xs text-[var(--text-muted)]">解释为何部分请求保持原文透传或回退</span>
      </div>

      <div className="p-4">
        {sorted.length === 0 ? (
          <EmptyState
            headingAs="h3"
            title="该时间窗口暂无未压缩记录"
            description="当代理遇到短文本、首次出现预热、上游缓存前缀保护或校验回退时，原因占比将汇总于此。"
          />
        ) : (
          <div className="space-y-3">
            {sorted.map((item) => {
              const info = explainReason({ reason_code: item.code, reason_label: item.label });
              const widthPct = maxShare > 0 ? Math.max(4, (item.share_pct / maxShare) * 100) : 0;
              return (
                <div key={item.code} data-reason-code={info.code} className="space-y-1">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                    <div className="flex min-w-0 items-center gap-2">
                      <StatusTag tone={info.tone} label={info.label} />
                      <span className="hidden truncate text-[var(--text-muted)] sm:inline">
                        {info.explanation}
                      </span>
                    </div>
                    <div className="flex shrink-0 items-center gap-3 font-mono tabular-nums">
                      <span className="text-[var(--text-muted)]">
                        {item.count.toLocaleString()} 次
                        {item.orig_tokens > 0 ? ` · ${formatCompactTokens(item.orig_tokens)} tok` : ''}
                      </span>
                      <strong className="w-12 text-right text-[var(--text-primary)]">
                        {item.share_pct.toFixed(0)}%
                      </strong>
                    </div>
                  </div>
                  <div className="h-2 w-full overflow-hidden rounded-[2px] bg-[var(--bg-inset)]">
                    <div
                      className={`h-full rounded-[2px] transition-[width] duration-200 ${barToneClass(info.tone)}`}
                      style={{ width: `${widthPct.toFixed(1)}%` }}
                    />
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>
    </section>
  );
}
