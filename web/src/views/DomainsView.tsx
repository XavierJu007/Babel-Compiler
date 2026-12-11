import type { ViewProps } from './ProxyView';
import EmptyState from '../components/ui/EmptyState';
import StatusTag from '../components/ui/StatusTag';

export default function DomainsView(_props: ViewProps) {
  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-base font-semibold text-[var(--text-primary)]">领域词典库</h1>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            管理内置、全局（~/.babel_domains）与工作区（domains/）专业术语词包
          </p>
        </div>
        <StatusTag tone="neutral" label="schema_version 1" />
      </div>

      <EmptyState
        title="领域包编辑器与热重载"
        description="查看只读内置词典或编辑自定义领域覆盖规则，支持一键校验与热更新。"
      />
    </section>
  );
}
