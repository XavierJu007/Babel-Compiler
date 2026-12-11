import type { ViewProps } from './ProxyView';
import DiffViewer from '../components/ui/DiffViewer';
import StatusTag from '../components/ui/StatusTag';

export default function HistoryView(_props: ViewProps) {
  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-base font-semibold text-[var(--text-primary)]">历史记录</h1>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            30 天持久化脱敏审计记录、决策筛选与前后对照
          </p>
        </div>
        <StatusTag tone="neutral" label="30d 持久化审计" />
      </div>

      <DiffViewer
        original={'∀payment callback\nverify signature and order amount before state transition.'}
        compiled={'∀payment callback\n├flow: verify sig→check{order_id,amount}\n└only if pass: pending→paid'}
      />
    </section>
  );
}
