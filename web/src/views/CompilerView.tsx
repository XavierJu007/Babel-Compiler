import type { ViewProps } from './ProxyView';
import DecryptedText from '../components/react-bits/DecryptedText';
import EmptyState from '../components/ui/EmptyState';
import StatusTag from '../components/ui/StatusTag';

export default function CompilerView(_props: ViewProps) {
  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-base font-semibold text-[var(--text-primary)]">
            <DecryptedText text="提示词编译台" animateOn="view" sequential speed={25} />
          </h1>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            零 LLM 潜力预分析、SSE 流式巴别语编译与结构/语义等价门禁
          </p>
        </div>
        <StatusTag tone="info" label="mixed · semantic-gate-v2" />
      </div>

      <EmptyState
        title="独立提示词编译工作台"
        description="支持自动/本地极速/分段并行编译策略，实时接收 SSE stage、delta 与 reset 事件，并校验字面量不变量。"
      />
    </section>
  );
}
