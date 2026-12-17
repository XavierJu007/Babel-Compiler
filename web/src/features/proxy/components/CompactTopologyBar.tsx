import { useState } from 'react';
import { ArrowRight, ChevronDown, ChevronUp, Cpu, Globe, Server } from 'lucide-react';
import type {
  CircuitStatus,
  ProxyBreakdown,
  ProxyMetrics,
  ProxyMode,
  ProxySetupInfo,
  ProxySpeedSummary,
} from '../../../api/types';
import ProxyPipelineStrip from '../../../components/proxy/ProxyPipelineStrip';
import Button from '../../../components/ui/Button';
import StatusTag from '../../../components/ui/StatusTag';
import { useRuntime } from '../../../runtime/RuntimeContext';

export interface CompactTopologyBarProps {
  listenAddr?: string;
  profileModel?: string;
  dryRun: boolean;
  proxyMode?: ProxyMode;
  fullSavingsRatePct: number;
  circuit?: CircuitStatus;
  metrics?: ProxyMetrics;
  proxySpeed?: ProxySpeedSummary;
  breakdown?: ProxyBreakdown;
  setup?: ProxySetupInfo;
  upstreams?: {
    openai?: string;
    anthropic?: string;
    gemini?: string;
    fallbackUrl?: string;
  };
}

export default function CompactTopologyBar({
  listenAddr,
  profileModel,
  dryRun,
  proxyMode,
  fullSavingsRatePct,
  circuit,
  metrics,
  proxySpeed,
  breakdown,
  setup,
  upstreams,
}: CompactTopologyBarProps) {
  const { isOffline, compiler } = useRuntime();
  const [expanded, setExpanded] = useState(false);

  const requestsTotal = Math.max(0, Number(metrics?.requests_total ?? 0));
  const upstreamErrors = Math.max(0, Number(metrics?.upstream_error_total ?? 0));
  const byProto = breakdown?.by_protocol ?? {};

  const activeClients = Object.entries(byProto)
    .filter(([, stat]) => (stat?.requests ?? 0) > 0)
    .sort((a, b) => (b[1]?.requests ?? 0) - (a[1]?.requests ?? 0))
    .map(([key]) =>
      key === 'anthropic' ? 'Anthropic / Claude' : key === 'openai' ? 'OpenAI / Codex' : key === 'gemini' ? 'Gemini' : key,
    );

  const configuredProtocols = [
    (setup?.upstream_profile?.anthropic_url || setup?.upstream_anthropic || upstreams?.anthropic) ? 'Anthropic' : '',
    (setup?.upstream_profile?.openai_url || setup?.upstream_openai || upstreams?.openai) ? 'OpenAI' : '',
    (setup?.upstream_profile?.gemini_url || setup?.upstream_gemini || upstreams?.gemini) ? 'Gemini' : '',
  ].filter(Boolean);

  const upstreamStatus = isOffline
    ? { label: '状态已过期', tone: 'neutral' as const }
    : upstreamErrors > 0
      ? { label: `异常 ${upstreamErrors}`, tone: 'error' as const }
      : configuredProtocols.length > 0
        ? { label: '正常', tone: 'ok' as const }
        : { label: '未配置', tone: 'warn' as const };

  return (
    <div className="space-y-2" data-testid="compact-topology-bar">
      <div className="babel-hairline-panel flex flex-wrap items-center justify-between gap-3 px-4 py-2.5 text-xs">
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2 sm:gap-3">
          {/* Client node */}
          <div className="flex items-center gap-1.5 font-mono">
            <Globe className="h-3.5 w-3.5 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
            <span className="font-semibold text-[var(--text-primary)]">
              {activeClients.length > 0 ? activeClients.join(' / ') : 'AI 客户端'}
            </span>
            <span className="shrink-0 whitespace-nowrap text-[var(--text-muted)] tabular-nums">
              {requestsTotal.toLocaleString()} req
            </span>
          </div>

          <ArrowRight className="h-3.5 w-3.5 shrink-0 text-[var(--text-faint)]" aria-hidden="true" />

          {/* Babel node */}
          <div className="flex items-center gap-1.5 font-mono">
            <Cpu className="h-3.5 w-3.5 shrink-0 text-[var(--accent-primary)]" aria-hidden="true" />
            <span className="font-semibold text-[var(--text-primary)]">Babel</span>
            <span className="text-[var(--status-ok)] tabular-nums">
              {fullSavingsRatePct.toFixed(1)}%
            </span>
            {!isOffline && (
              <span className="hidden text-[var(--text-muted)] sm:inline">
                (
                {compiler === 'circuit_open'
                  ? '熔断直通'
                  : proxyMode === 'passthrough'
                    ? '仅透传'
                    : dryRun || proxyMode === 'dry_run'
                      ? 'Dry-Run'
                      : compiler === 'local_only'
                        ? '本地压缩'
                        : '实时编译'}
                )
              </span>
            )}
          </div>

          <ArrowRight className="h-3.5 w-3.5 shrink-0 text-[var(--text-faint)]" aria-hidden="true" />

          {/* Upstream node */}
          <div className="flex items-center gap-1.5 font-mono">
            <Server className="h-3.5 w-3.5 shrink-0 text-[var(--status-ok)]" aria-hidden="true" />
            <span className="font-semibold text-[var(--text-primary)]">
              {configuredProtocols.length > 0 ? configuredProtocols.join(' · ') : 'Upstream'}
            </span>
            <StatusTag tone={upstreamStatus.tone} label={upstreamStatus.label} />
          </div>
        </div>

        <Button
          size="sm"
          variant="ghost"
          aria-expanded={expanded}
          onClick={() => setExpanded((v) => !v)}
        >
          {expanded ? (
            <>
              <ChevronUp className="h-3.5 w-3.5" aria-hidden="true" />
              <span>收起明细</span>
            </>
          ) : (
            <>
              <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
              <span>链路详情</span>
            </>
          )}
        </Button>
      </div>

      {expanded && (
        <ProxyPipelineStrip
          listenAddr={listenAddr}
          profileModel={profileModel}
          dryRun={dryRun}
          offline={isOffline}
          circuit={circuit}
          metrics={metrics}
          proxySpeed={proxySpeed}
          breakdown={breakdown}
          setup={setup}
          upstreams={upstreams}
        />
      )}
    </div>
  );
}
