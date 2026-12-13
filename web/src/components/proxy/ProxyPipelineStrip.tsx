import { ArrowRight, Cpu, Globe, Server } from 'lucide-react';
import type {
  CircuitStatus,
  ProxyBreakdown,
  ProxyMetrics,
  ProxySetupInfo,
  ProxySpeedSummary,
} from '../../api/types';
import StatusTag from '../ui/StatusTag';
import { resolveProxyHost } from './formatters';

export interface ProxyPipelineStripProps {
  listenAddr?: string;
  profileModel?: string;
  dryRun: boolean;
  offline?: boolean;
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

function formatPct(num: number, den: number): string {
  if (den <= 0) return '0.0%';
  return `${((num / den) * 100).toFixed(1)}%`;
}

export default function ProxyPipelineStrip({
  listenAddr,
  profileModel,
  dryRun,
  offline = false,
  circuit,
  metrics,
  proxySpeed,
  breakdown,
  setup,
  upstreams,
}: ProxyPipelineStripProps) {
  const hostDisplay = listenAddr || resolveProxyHost();
  const requestsTotal = Math.max(0, Number(metrics?.requests_total ?? 0));
  const adoptedTotal = Math.max(0, Number(metrics?.adopted_total ?? 0));
  const passthroughTotal = Math.max(0, Number(metrics?.passthrough_total ?? 0));
  const bypassTotal = Math.max(0, Number(metrics?.bypass_total ?? 0));
  const cacheHit = Math.max(0, Number(metrics?.cache_hit_total ?? 0));
  const cacheMiss = Math.max(0, Number(metrics?.cache_miss_total ?? 0));
  const fastPathHits = Math.max(0, Number(metrics?.fast_path_hit_total ?? 0));
  const distilledCount = Math.max(
    0,
    Number(metrics?.tool_result_distilled_total ?? 0) + Number(metrics?.tool_result_compacted_total ?? 0),
  );
  const upstreamErrors = Math.max(0, Number(metrics?.upstream_error_total ?? 0));
  const upstreamCached = Math.max(0, Number(metrics?.upstream_cached_tokens_total ?? 0));

  const bypassAndPass = passthroughTotal + bypassTotal;
  const cacheAttempts = cacheHit + cacheMiss;
  const circuitState = circuit?.state || 'CLOSED';

  const byProto = breakdown?.by_protocol ?? {};
  const protoCounts = [
    { key: 'anthropic', label: 'Anthropic', count: Number(byProto.anthropic?.requests ?? 0) },
    { key: 'openai', label: 'OpenAI', count: Number(byProto.openai?.requests ?? 0) },
    { key: 'gemini', label: 'Gemini', count: Number(byProto.gemini?.requests ?? 0) },
  ];

  const openaiUrl = setup?.upstream_openai || upstreams?.openai || '';
  const anthropicUrl = setup?.upstream_anthropic || upstreams?.anthropic || '';
  const geminiUrl = setup?.upstream_gemini || upstreams?.gemini || '';
  const fallbackUrl = setup?.upstream_url || upstreams?.fallbackUrl || '';

  const upstreamEntries = [
    { name: 'Anthropic', url: anthropicUrl },
    { name: 'OpenAI', url: openaiUrl },
    { name: 'Gemini', url: geminiUrl },
  ];
  const configuredCount = upstreamEntries.filter((u) => Boolean(u.url)).length;

  const compilerActive = !offline && !dryRun && circuitState !== 'OPEN';
  const proxyStateTone = offline
    ? 'error'
    : circuitState === 'OPEN'
      ? 'degraded'
      : dryRun
        ? 'warn'
        : compilerActive
          ? 'ok'
          : 'neutral';
  const proxyStateLabel = offline
    ? '服务已断开（数据已过期）'
    : circuitState === 'OPEN'
      ? '熔断直通 (OPEN)'
      : dryRun
        ? 'Dry-Run 测算旁路'
        : '编译正常';

  return (
    <section
      aria-label="实时代理三段链路"
      data-testid="proxy-pipeline-strip"
      className="babel-hairline-panel overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2">
        <div className="flex items-center gap-2">
          <span className="font-mono text-xs font-semibold tracking-wider text-[var(--text-primary)]">
            LIVE 3-STEP PROXY PIPELINE
          </span>
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            Client → Babel Proxy {hostDisplay} → Upstream
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-2 font-mono text-xs tabular-nums">
          <StatusTag tone={proxyStateTone} label={proxyStateLabel} />
          <span className="text-[var(--text-muted)]">
            蒸馏 {String(proxySpeed?.tool_result_distill || 'off')}
          </span>
        </div>
      </div>

      <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] md:grid-cols-3 md:divide-x md:divide-y-0">
        {/* Step 1: Client */}
        <div className="flex flex-col justify-between gap-2 px-4 py-3">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <span className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] bg-[var(--bg-inset)] font-mono text-xs font-semibold text-[var(--accent-cyan)]">
                01
              </span>
              <Globe className="h-3.5 w-3.5 text-[var(--text-muted)]" aria-hidden="true" />
              <span className="text-xs font-semibold text-[var(--text-primary)]">客户端流量 (Client)</span>
            </div>
            <span className="font-mono text-xs font-medium text-[var(--text-primary)] tabular-nums">
              {requestsTotal.toLocaleString()} req
            </span>
          </div>

          <div className="flex flex-wrap items-center gap-1.5 font-mono text-xs tabular-nums">
            {protoCounts.map((item) => (
              <span
                key={item.key}
                className="rounded-[4px] bg-[var(--bg-inset)] px-2 py-0.5 text-[var(--text-secondary)]"
              >
                {item.label}:{' '}
                <strong className="font-semibold text-[var(--text-primary)]">
                  {item.count.toLocaleString()}
                </strong>
              </span>
            ))}
          </div>

          <div className="flex items-center justify-between text-xs text-[var(--text-muted)]">
            <span>保留原始 API Key 透传</span>
            <ArrowRight className="hidden h-3.5 w-3.5 text-[var(--accent-cyan)] md:inline" aria-hidden="true" />
          </div>
        </div>

        {/* Step 2: Babel Proxy */}
        <div className="flex flex-col justify-between gap-2 px-4 py-3">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2 min-w-0">
              <span className="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-[4px] bg-[var(--accent-tint)] font-mono text-xs font-semibold text-[var(--accent-primary)]">
                02
              </span>
              <Cpu className="h-3.5 w-3.5 shrink-0 text-[var(--accent-primary)]" aria-hidden="true" />
              <span className="truncate font-mono text-xs font-semibold text-[var(--text-primary)]">
                Babel {hostDisplay}
              </span>
            </div>
            <span className="shrink-0 font-mono text-xs text-[var(--status-ok)] tabular-nums">
              采纳 {formatPct(adoptedTotal, requestsTotal)}
            </span>
          </div>

          <div className="grid grid-cols-2 gap-x-3 gap-y-1 font-mono text-xs tabular-nums">
            <div className="text-[var(--text-muted)]">
              编译/极速:{' '}
              <span className="text-[var(--text-primary)]">
                {adoptedTotal.toLocaleString()} / {fastPathHits.toLocaleString()}
              </span>
            </div>
            <div className="text-[var(--text-muted)]">
              透传旁路:{' '}
              <span className="text-[var(--text-primary)]">
                {bypassAndPass.toLocaleString()} ({formatPct(bypassAndPass, requestsTotal)})
              </span>
            </div>
            <div className="text-[var(--text-muted)]">
              缓存命中:{' '}
              <span className="text-[var(--accent-cyan)]">
                {cacheHit.toLocaleString()} ({formatPct(cacheHit, cacheAttempts)})
              </span>
            </div>
            <div className="text-[var(--text-muted)]">
              蒸馏压缩:{' '}
              <span className="text-[var(--text-primary)]">{distilledCount.toLocaleString()} 次</span>
            </div>
          </div>

          <div className="flex items-center justify-between text-xs text-[var(--text-muted)]">
            <span className="truncate font-mono">
              编译器: {profileModel || 'lossless-only'}
            </span>
            <ArrowRight className="hidden h-3.5 w-3.5 text-[var(--accent-primary)] md:inline" aria-hidden="true" />
          </div>
        </div>

        {/* Step 3: Upstream */}
        <div className="flex flex-col justify-between gap-2 px-4 py-3">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <span className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] bg-[var(--bg-inset)] font-mono text-xs font-semibold text-[var(--status-ok)]">
                03
              </span>
              <Server className="h-3.5 w-3.5 text-[var(--text-muted)]" aria-hidden="true" />
              <span className="text-xs font-semibold text-[var(--text-primary)]">上游模型 (Upstream)</span>
            </div>
            <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
              {configuredCount}/3 通道就绪
            </span>
          </div>

          <div className="flex flex-wrap items-center gap-1.5 font-mono text-xs">
            {upstreamEntries.map((item) => (
              <span
                key={item.name}
                title={item.url || `${item.name} 未显式配置`}
                className="inline-flex items-center gap-1.5 rounded-[4px] bg-[var(--bg-inset)] px-2 py-0.5 text-[var(--text-secondary)]"
              >
                <span
                  className={`h-1.5 w-1.5 rounded-[1px] ${
                    item.url ? 'bg-[var(--status-ok)]' : 'bg-[var(--text-faint)]'
                  }`}
                  aria-hidden="true"
                />
                <span>{item.name}</span>
              </span>
            ))}
            {fallbackUrl && (
              <span
                title={fallbackUrl}
                className="rounded-[4px] bg-[var(--bg-inset)] px-2 py-0.5 text-[var(--text-muted)]"
              >
                默认回退
              </span>
            )}
          </div>

          <div className="flex items-center justify-between font-mono text-xs text-[var(--text-muted)] tabular-nums">
            <span>上游缓存命中 {upstreamCached.toLocaleString()} tok</span>
            <span className={upstreamErrors > 0 ? 'text-[var(--status-error)]' : ''}>
              错误 {upstreamErrors}
            </span>
          </div>
        </div>
      </div>
    </section>
  );
}
