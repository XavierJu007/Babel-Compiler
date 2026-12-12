import StatusTag, { type StatusTone } from '../ui/StatusTag';

export interface UpstreamUrlsSectionProps {
  upstreamAnthropic: string;
  upstreamOpenAI: string;
  upstreamGemini: string;
  upstreamUrl: string;
  compilerBaseUrl?: string;
  compilerInputPrice: string;
  compilerOutputPrice: string;
  consumerInputPrice: string;
  cacheReadDiscount: string;
  busy: boolean;
  onChange: (patch: {
    upstreamAnthropic?: string;
    upstreamOpenAI?: string;
    upstreamGemini?: string;
    upstreamUrl?: string;
    compilerInputPrice?: string;
    compilerOutputPrice?: string;
    consumerInputPrice?: string;
    cacheReadDiscount?: string;
  }) => void;
}

interface EndpointStatus {
  label: 'Configured' | 'Missing' | 'Fallback risk';
  tone: StatusTone;
  note?: string;
}

function getUpstreamStatus(
  specificUrl: string,
  genericFallbackUrl: string,
  compilerBaseUrl: string,
  isOpenAI: boolean,
): EndpointStatus {
  if (specificUrl.trim()) {
    return { label: 'Configured', tone: 'ok' };
  }
  if (genericFallbackUrl.trim()) {
    return { label: 'Configured', tone: 'info', note: 'via upstream_url' };
  }
  if (isOpenAI && compilerBaseUrl.trim()) {
    return {
      label: 'Fallback risk',
      tone: 'warn',
      note: 'OpenAI 留空将回退到编译模型地址',
    };
  }
  return { label: 'Missing', tone: isOpenAI ? 'warn' : 'neutral' };
}

export default function UpstreamUrlsSection({
  upstreamAnthropic,
  upstreamOpenAI,
  upstreamGemini,
  upstreamUrl,
  compilerBaseUrl = '',
  compilerInputPrice,
  compilerOutputPrice,
  consumerInputPrice,
  cacheReadDiscount,
  busy,
  onChange,
}: UpstreamUrlsSectionProps) {
  const anthropicStatus = getUpstreamStatus(upstreamAnthropic, upstreamUrl, compilerBaseUrl, false);
  const openAIStatus = getUpstreamStatus(upstreamOpenAI, upstreamUrl, compilerBaseUrl, true);
  const geminiStatus = getUpstreamStatus(upstreamGemini, upstreamUrl, compilerBaseUrl, false);

  const configuredCount = [anthropicStatus, openAIStatus, geminiStatus].filter(
    (s) => s.label === 'Configured',
  ).length;

  return (
    <section
      className="babel-hairline-panel border-l-2 border-l-[var(--accent-cyan)] space-y-4 p-4"
      aria-label="协议上游路由配置"
    >
      <div className="flex flex-wrap items-start justify-between gap-2 border-b border-[var(--border-hairline)] pb-2.5">
        <div>
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-xs font-medium text-[var(--accent-cyan)]">
              ROLE 1 · UPSTREAM ENDPOINTS
            </span>
            <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">
              透明代理上游路由 (Upstream Provider Endpoints)
            </h2>
          </div>
          <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
            客户端流量原本访问的官方或中转站地址；客户端自身 API Key 保持原样透传，与下方编译模型完全独立。
          </p>
        </div>
        <StatusTag
          tone={openAIStatus.label === 'Fallback risk' ? 'warn' : configuredCount > 0 ? 'ok' : 'warn'}
          label={
            openAIStatus.label === 'Fallback risk'
              ? 'Fallback risk'
              : configuredCount > 0
                ? `Configured (${configuredCount}/3)`
                : 'Missing'
          }
        />
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <label className="block space-y-1">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-[var(--text-muted)]">Anthropic (/v1/messages)</span>
            <StatusTag tone={anthropicStatus.tone} label={anthropicStatus.label} />
          </div>
          <input
            type="text"
            aria-label="Anthropic 上游地址"
            disabled={busy}
            value={upstreamAnthropic}
            onChange={(e) => onChange({ upstreamAnthropic: e.target.value })}
            placeholder="https://api.anthropic.com"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
          {anthropicStatus.note && (
            <span className="block font-mono text-xs text-[var(--text-muted)]">{anthropicStatus.note}</span>
          )}
        </label>

        <label className="block space-y-1">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-[var(--text-muted)]">OpenAI (/v1/*)</span>
            <StatusTag tone={openAIStatus.tone} label={openAIStatus.label} />
          </div>
          <input
            type="text"
            aria-label="OpenAI 上游地址"
            disabled={busy}
            value={upstreamOpenAI}
            onChange={(e) => onChange({ upstreamOpenAI: e.target.value })}
            placeholder="https://api.openai.com/v1"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
          {openAIStatus.note && (
            <span
              className={`block font-mono text-xs ${
                openAIStatus.label === 'Fallback risk' ? 'text-[var(--status-warn)]' : 'text-[var(--text-muted)]'
              }`}
            >
              {openAIStatus.note}
            </span>
          )}
        </label>

        <label className="block space-y-1">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-[var(--text-muted)]">Gemini (/v1beta/*)</span>
            <StatusTag tone={geminiStatus.tone} label={geminiStatus.label} />
          </div>
          <input
            type="text"
            aria-label="Gemini 上游地址"
            disabled={busy}
            value={upstreamGemini}
            onChange={(e) => onChange({ upstreamGemini: e.target.value })}
            placeholder="https://generativelanguage.googleapis.com"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
          {geminiStatus.note && (
            <span className="block font-mono text-xs text-[var(--text-muted)]">{geminiStatus.note}</span>
          )}
        </label>
      </div>

      <label className="block space-y-1">
        <span className="text-xs font-medium text-[var(--text-muted)]">通用回退上游基址 (upstream_url)</span>
        <input
          type="text"
          aria-label="通用回退上游基址"
          disabled={busy}
          value={upstreamUrl}
          onChange={(e) => onChange({ upstreamUrl: e.target.value })}
          placeholder="可选；当对应协议专属上游留空时回退到此基址"
          className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
        />
      </label>

      <details className="border-t border-[var(--border-subtle)] pt-3">
        <summary className="text-xs font-medium text-[var(--text-secondary)]">
          可选：成本费率与缓存折扣率（用于本地 ROI 美元估算）
        </summary>
        <div className="mt-3 grid grid-cols-1 gap-3 rounded-[4px] bg-[var(--bg-inset)] p-3 sm:grid-cols-2 lg:grid-cols-4">
          <label className="block space-y-1">
            <span className="text-xs text-[var(--text-muted)]">编译输入 USD/1M</span>
            <input
              type="number"
              min={0}
              step="0.001"
              aria-label="编译输入单价"
              disabled={busy}
              value={compilerInputPrice}
              onChange={(e) => onChange({ compilerInputPrice: e.target.value })}
              placeholder="0.14"
              className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
            />
          </label>
          <label className="block space-y-1">
            <span className="text-xs text-[var(--text-muted)]">编译输出 USD/1M</span>
            <input
              type="number"
              min={0}
              step="0.001"
              aria-label="编译输出单价"
              disabled={busy}
              value={compilerOutputPrice}
              onChange={(e) => onChange({ compilerOutputPrice: e.target.value })}
              placeholder="0.28"
              className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
            />
          </label>
          <label className="block space-y-1">
            <span className="text-xs text-[var(--text-muted)]">消费输入 USD/1M</span>
            <input
              type="number"
              min={0}
              step="0.001"
              aria-label="消费输入单价"
              disabled={busy}
              value={consumerInputPrice}
              onChange={(e) => onChange({ consumerInputPrice: e.target.value })}
              placeholder="3.00"
              className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
            />
          </label>
          <label className="block space-y-1">
            <span className="text-xs text-[var(--text-muted)]">缓存读取折扣 [0..1]</span>
            <input
              type="number"
              min={0}
              max={1}
              step="0.05"
              aria-label="缓存读取折扣率"
              disabled={busy}
              value={cacheReadDiscount}
              onChange={(e) => onChange({ cacheReadDiscount: e.target.value })}
              placeholder="0.9"
              className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2 font-mono text-xs text-[var(--text-primary)] tabular-nums"
            />
          </label>
        </div>
      </details>
    </section>
  );
}
