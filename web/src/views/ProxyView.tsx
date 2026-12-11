import type { HealthResponse } from '../api/types';
import CountUp from '../components/react-bits/CountUp';
import SpotlightCard from '../components/react-bits/SpotlightCard';
import EmptyState from '../components/ui/EmptyState';
import StatusTag from '../components/ui/StatusTag';

export interface ViewProps {
  health: HealthResponse | null;
  authRevision: number;
}

export default function ProxyView({ health }: ViewProps) {
  const requests = health?.metrics?.requests_total ?? 0;
  const saved = health?.metrics?.adopted_saved_tokens_total ?? 0;
  const dryRun = health?.proxy_speed?.dry_run ?? false;

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-base font-semibold text-[var(--text-primary)]">透明代理</h1>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            多协议代理请求流监控、熔断恢复与客户端接入指南
          </p>
        </div>
        <div className="flex items-center gap-2">
          <StatusTag tone={dryRun ? 'warn' : 'ok'} label={dryRun ? 'Dry-Run 观察模式' : '实时编译启用'} />
          <StatusTag tone="info" label={`方案 ${health?.profile?.name || 'default'}`} />
        </div>
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">累计代理请求</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--text-primary)]">
            <CountUp to={requests} />
          </div>
        </SpotlightCard>
        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">已采用节省 Token</div>
          <div className="mt-1 font-mono text-2xl font-semibold text-[var(--status-ok)]">
            <CountUp to={saved} />
          </div>
        </SpotlightCard>
        <SpotlightCard>
          <div className="text-xs text-[var(--text-muted)]">编译器熔断状态</div>
          <div className="mt-1.5">
            <StatusTag
              tone={health?.circuit?.state === 'OPEN' ? 'error' : 'ok'}
              label={health?.circuit?.state || 'CLOSED'}
            />
          </div>
        </SpotlightCard>
      </div>

      <EmptyState
        title="代理实时日志流就绪"
        description="连接 Claude Code、Codex CLI、Gemini CLI 或 OpenAI SDK 后，此处将实时展示请求压缩决策与节省明细。"
      />
    </section>
  );
}
