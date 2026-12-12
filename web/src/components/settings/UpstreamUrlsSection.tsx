export interface UpstreamUrlsSectionProps {
  upstreamAnthropic: string;
  upstreamOpenAI: string;
  upstreamGemini: string;
  upstreamUrl: string;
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

export default function UpstreamUrlsSection({
  upstreamAnthropic,
  upstreamOpenAI,
  upstreamGemini,
  upstreamUrl,
  compilerInputPrice,
  compilerOutputPrice,
  consumerInputPrice,
  cacheReadDiscount,
  busy,
  onChange,
}: UpstreamUrlsSectionProps) {
  return (
    <section className="babel-hairline-panel space-y-4 p-4" aria-label="协议上游路由配置">
      <div className="border-b border-[var(--border-hairline)] pb-2.5">
        <h2 className="m-0 text-sm font-semibold text-[var(--text-primary)]">透明代理上游路由 (Upstream URLs)</h2>
        <p className="m-0 mt-0.5 text-xs text-[var(--text-muted)]">
          客户端原本访问的官方或中转站地址；客户端自身 API Key 保持原样透传。
        </p>
      </div>

      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <label className="block space-y-1">
          <span className="text-[11px] font-medium text-[var(--text-muted)]">Anthropic (/v1/messages)</span>
          <input
            type="text"
            aria-label="Anthropic 上游地址"
            disabled={busy}
            value={upstreamAnthropic}
            onChange={(e) => onChange({ upstreamAnthropic: e.target.value })}
            placeholder="https://api.anthropic.com"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-[11px] font-medium text-[var(--text-muted)]">OpenAI (/v1/*)</span>
          <input
            type="text"
            aria-label="OpenAI 上游地址"
            disabled={busy}
            value={upstreamOpenAI}
            onChange={(e) => onChange({ upstreamOpenAI: e.target.value })}
            placeholder="https://api.openai.com/v1"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>

        <label className="block space-y-1">
          <span className="text-[11px] font-medium text-[var(--text-muted)]">Gemini (/v1beta/*)</span>
          <input
            type="text"
            aria-label="Gemini 上游地址"
            disabled={busy}
            value={upstreamGemini}
            onChange={(e) => onChange({ upstreamGemini: e.target.value })}
            placeholder="https://generativelanguage.googleapis.com"
            className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)]"
          />
        </label>
      </div>

      <label className="block space-y-1">
        <span className="text-[11px] font-medium text-[var(--text-muted)]">通用回退上游基址 (upstream_url)</span>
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

      <details className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2">
        <summary className="text-xs font-medium text-[var(--text-secondary)]">
          可选：成本费率与缓存折扣率（用于本地 ROI 美元估算）
        </summary>
        <div className="mt-3 grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <label className="block space-y-1">
            <span className="text-[11px] text-[var(--text-muted)]">编译输入 USD/1M</span>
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
            <span className="text-[11px] text-[var(--text-muted)]">编译输出 USD/1M</span>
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
            <span className="text-[11px] text-[var(--text-muted)]">消费输入 USD/1M</span>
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
            <span className="text-[11px] text-[var(--text-muted)]">缓存读取折扣 [0..1]</span>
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
