import type { ViewProps } from './ProxyView';
import EmptyState from '../components/ui/EmptyState';
import StatusTag from '../components/ui/StatusTag';

export default function SettingsView({ health }: ViewProps) {
  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-base font-semibold text-[var(--text-primary)]">方案与上游设置</h1>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            配置编译模型、协议上游地址、独立校验路由、备用方案与本地费率
          </p>
        </div>
        <StatusTag tone="info" label={`当前方案 ${health?.profile?.name || 'default'}`} />
      </div>

      <EmptyState
        title="多方案配置中心"
        description="管理 Anthropic / OpenAI / Gemini 上游路由、fallback_profile 自动故障转移与会话级 BABEL_AUTH_TOKEN 凭据。"
      />
    </section>
  );
}
