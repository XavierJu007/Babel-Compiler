import type { ViewProps } from './ProxyView';
import EmptyState from '../components/ui/EmptyState';
import StatusTag from '../components/ui/StatusTag';

export default function InsightsView({ health }: ViewProps) {
  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-base font-semibold text-[var(--text-primary)]">节省看板</h1>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            1h / 24h / 7d 跨通道 Token 节省趋势与投入产出比（ROI）分析
          </p>
        </div>
        <StatusTag
          tone="neutral"
          label={`计量编码 ${health?.profile?.token_encoding || 'estimate'}`}
        />
      </div>

      <EmptyState
        title="时序节省遥测面板"
        description="将按 1 小时、24 小时与 7 天粒度汇总代理采用、独立编译与 Dry-Run 潜在节省数据。"
      />
    </section>
  );
}
