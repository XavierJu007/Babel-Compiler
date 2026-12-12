import { Activity, Plus, Zap } from 'lucide-react';
import type { CompileStrategy, PromptAnalysis } from '../../api/types';
import StatusTag from '../ui/StatusTag';

export interface RoutePreview {
  label: string;
  isFastSkip: boolean;
}

export function estimateTokensQuick(text: string): number {
  if (!text) return 0;
  let nonAscii = 0;
  for (const ch of text) {
    if (ch.charCodeAt(0) > 0x7f) nonAscii++;
  }
  const ascii = text.length - nonAscii;
  return Math.max(1, Math.ceil(nonAscii / 1.45 + ascii / 3.8));
}

function looksLikeNonProse(text: string): boolean {
  const trimmed = text.trim();
  if (trimmed.length < 2) return false;
  if ((trimmed.startsWith('{') && trimmed.endsWith('}')) || (trimmed.startsWith('[') && trimmed.endsWith(']'))) {
    try {
      JSON.parse(trimmed);
      return true;
    } catch {
      return false;
    }
  }
  return (
    (trimmed.startsWith('```') && trimmed.endsWith('```') && trimmed.indexOf('```', 3) === trimmed.length - 3) ||
    (trimmed.startsWith('~~~') && trimmed.endsWith('~~~') && trimmed.indexOf('~~~', 3) === trimmed.length - 3)
  );
}

export function predictCompileRoute(text: string, strategy: CompileStrategy | 'local_fast'): RoutePreview | null {
  const trimmed = text.trim();
  if (!trimmed) return null;

  const codePoints = Array.from(trimmed).length;
  const estTok = estimateTokensQuick(text);

  if (strategy === 'local' || strategy === 'local_fast') {
    return { label: '<1ms 本地无损策略（零 LLM 调用）', isFastSkip: true };
  }

  const isEnglishOnly = /[A-Za-z]/.test(trimmed) && !/[\u4e00-\u9fff\u3040-\u30ff\uac00-\ud7af]/.test(trimmed);
  const parallelThresh = isEnglishOnly ? 5000 : 2000;
  const sectionThresh = isEnglishOnly ? 2800 : 900;
  const hasSectionBoundary =
    /\r?\n\s*\r?\n|\r?\n(?:#{1,3}\s|[一二三四五六七八九十]+、|第[一二三四五六七八九十\d]+[章节部分])/.test(text);

  if (strategy === 'deep') {
    return codePoints > parallelThresh || (codePoints > sectionThresh && hasSectionBoundary)
      ? { label: '分段并行语义编译（LLM）', isFastSkip: false }
      : { label: '单次深度语义编译（LLM）', isFastSkip: false };
  }

  if (looksLikeNonProse(text)) {
    return { label: '<1ms JSON/代码本地快路径跳过 LLM', isFastSkip: true };
  }
  if (codePoints < 180 || estTok < 80) {
    return { label: '<1ms 短文本直通 / 本地跳过（防膨胀）', isFastSkip: true };
  }
  if (codePoints > parallelThresh || (codePoints > sectionThresh && hasSectionBoundary)) {
    return { label: '自动策略 · 分段并行语义编译', isFastSkip: false };
  }
  return { label: '自动策略 · 单次语义编译', isFastSkip: false };
}

export interface CompileInsightBarProps {
  analysis: PromptAnalysis | null;
  analyzing: boolean;
  analyzeError: string;
  routePreview: RoutePreview | null;
  selectedDomains: string[];
  onApplyDomain: (domainName: string) => void;
}

const STRATEGY_LABELS: Record<string, string> = {
  passthrough: '原样直通 (<1ms)',
  local_fast: '本地无损 (<1ms)',
  llm_compile: '语义编译 (LLM)',
  llm_parallel: '并行语义编译 (LLM)',
};

export default function CompileInsightBar({
  analysis,
  analyzing,
  analyzeError,
  routePreview,
  selectedDomains,
  onApplyDomain,
}: CompileInsightBarProps) {
  if (!routePreview && !analysis && !analyzing && !analyzeError) {
    return null;
  }

  const isFastRecommendation =
    analysis?.recommended_strategy === 'passthrough' || analysis?.recommended_strategy === 'local_fast';

  return (
    <div
      role="status"
      aria-live="polite"
      className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2 text-xs"
    >
      <div className="flex flex-wrap items-center gap-2">
        {routePreview && (
          <StatusTag
            tone={routePreview.isFastSkip ? 'ok' : 'info'}
            label={routePreview.label}
          />
        )}

        {analyzing && (
          <span className="inline-flex items-center gap-1 font-mono text-[11px] text-[var(--text-muted)]">
            <Activity className="h-3 w-3 animate-pulse" aria-hidden="true" />
            正在分析潜力…
          </span>
        )}

        {analysis && !analyzing && (
          <>
            <span className="font-mono text-[11px] text-[var(--text-secondary)] tabular-nums">
              {analysis.original_tokens} tok [{analysis.measurement_encoding || 'estimate'}] · 语言{' '}
              {analysis.language || 'unknown'} · 保护字面量{' '}
              {Math.round((analysis.protected_ratio || 0) * 100)}% ({analysis.protected_tokens} tok)
              {(analysis.json_tokens || 0) > 0
                ? ` · JSON ${analysis.json_tokens} tok (${Math.round((analysis.json_ratio || 0) * 100)}%)`
                : ''}
            </span>

            {analysis.local_fast_changed && analysis.local_fast_saved_tokens > 0 && (
              <StatusTag
                tone="ok"
                label={`<1ms 本地无损可省 ${analysis.local_fast_saved_tokens} tok (-${Number(
                  analysis.local_fast_saved_pct || 0,
                ).toFixed(1)}%)`}
              />
            )}

            <StatusTag
              tone={isFastRecommendation ? 'ok' : 'info'}
              label={`建议：${STRATEGY_LABELS[analysis.recommended_strategy] || analysis.recommended_strategy}${
                analysis.estimated_break_even_turns > 0
                  ? ` · 约 ${analysis.estimated_break_even_turns} 轮回本`
                  : ' · 零额外成本'
              }`}
            />
          </>
        )}
      </div>

      {analysis && !analyzing && (
        <>
          {Array.isArray(analysis.suggested_domains) && analysis.suggested_domains.length > 0 && (
            <div className="mt-2 flex flex-wrap items-center gap-1.5">
              <span className="inline-flex items-center gap-1 text-[11px] text-[var(--text-muted)]">
                <Zap className="h-3 w-3 text-[var(--accent-cyan)]" aria-hidden="true" />
                推荐领域：
              </span>
              {analysis.suggested_domains.map((dom) => {
                if (!dom?.name) return null;
                const enabled = selectedDomains.includes(dom.name);
                return (
                  <button
                    key={dom.name}
                    type="button"
                    disabled={enabled}
                    onClick={() => onApplyDomain(dom.name)}
                    className="inline-flex items-center gap-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-2 py-0.5 text-[11px] text-[var(--text-primary)] hover:border-[var(--accent-primary)] disabled:opacity-55"
                  >
                    <Plus className="h-3 w-3" aria-hidden="true" />
                    <span>
                      {dom.name}
                      {dom.label ? ` (${dom.label})` : ''}
                    </span>
                  </button>
                );
              })}
            </div>
          )}

          {Array.isArray(analysis.reasons) && analysis.reasons.length > 0 && (
            <p className="m-0 mt-1.5 text-[11px] leading-relaxed text-[var(--text-muted)]">
              {analysis.reasons[0]}
            </p>
          )}
        </>
      )}

      {analyzeError && !analyzing && (
        <p className="m-0 mt-1 text-[11px] text-[var(--status-warn)]">{analyzeError}</p>
      )}
    </div>
  );
}
