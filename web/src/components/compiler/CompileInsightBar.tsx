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
  const accentBorder = routePreview?.isFastSkip
    ? 'border-l-[var(--status-ok)]'
    : 'border-l-[var(--accent-primary)]';

  return (
    <div
      role="status"
      aria-live="polite"
      className={`rounded-[4px] border-l-2 ${accentBorder} bg-[var(--bg-inset)] px-3 py-2.5 text-xs`}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-2">
          {routePreview && (
            <StatusTag
              tone={routePreview.isFastSkip ? 'ok' : 'info'}
              label={routePreview.label}
            />
          )}

          {analyzing && (
            <span className="inline-flex items-center gap-1.5 font-mono text-xs text-[var(--text-muted)]">
              <Activity className="h-3 w-3 animate-pulse" aria-hidden="true" />
              <span>正在分析潜力…</span>
            </span>
          )}
        </div>

        {analysis && !analyzing && (
          <StatusTag
            tone={isFastRecommendation ? 'ok' : 'info'}
            label={`建议：${STRATEGY_LABELS[analysis.recommended_strategy] || analysis.recommended_strategy}${
              analysis.estimated_break_even_turns > 0
                ? ` · 约 ${analysis.estimated_break_even_turns} 轮回本`
                : ' · 零额外成本'
            }`}
          />
        )}
      </div>

      {analysis && !analyzing && (
        <div className="mt-2 space-y-2 border-t border-[var(--border-subtle)] pt-2">
          <div className="grid grid-cols-2 gap-x-4 gap-y-1.5 font-mono text-xs tabular-nums sm:grid-cols-4">
            <div>
              <span className="text-[var(--text-muted)]">输入规模 </span>
              <span className="text-[var(--text-primary)]">
                {analysis.original_tokens} tok
              </span>
              <span className="ml-1 text-[var(--text-faint)]">[{analysis.measurement_encoding || 'estimate'}]</span>
            </div>
            <div>
              <span className="text-[var(--text-muted)]">语言 </span>
              <span className="text-[var(--text-primary)]">{analysis.language || 'unknown'}</span>
            </div>
            <div>
              <span className="text-[var(--text-muted)]">保护字面量 </span>
              <span className="text-[var(--text-primary)]">
                {Math.round((analysis.protected_ratio || 0) * 100)}% ({analysis.protected_tokens} tok)
              </span>
            </div>
            <div>
              {(analysis.json_tokens || 0) > 0 ? (
                <>
                  <span className="text-[var(--text-muted)]">JSON </span>
                  <span className="text-[var(--text-primary)]">
                    {analysis.json_tokens} tok ({Math.round((analysis.json_ratio || 0) * 100)}%)
                  </span>
                </>
              ) : analysis.local_fast_changed && analysis.local_fast_saved_tokens > 0 ? (
                <>
                  <span className="text-[var(--text-muted)]">本地快路径 </span>
                  <span className="text-[var(--status-ok)]">
                    -{analysis.local_fast_saved_tokens} tok (-{Number(analysis.local_fast_saved_pct || 0).toFixed(1)}%)
                  </span>
                </>
              ) : (
                <>
                  <span className="text-[var(--text-muted)]">散文占比 </span>
                  <span className="text-[var(--text-primary)]">{analysis.prose_tokens} tok</span>
                </>
              )}
            </div>
          </div>

          {analysis.local_fast_changed && analysis.local_fast_saved_tokens > 0 && (analysis.json_tokens || 0) > 0 && (
            <div className="font-mono text-xs text-[var(--status-ok)] tabular-nums">
              &lt;1ms 本地无损可省 {analysis.local_fast_saved_tokens} tok (-
              {Number(analysis.local_fast_saved_pct || 0).toFixed(1)}%)
            </div>
          )}

          {Array.isArray(analysis.suggested_domains) && analysis.suggested_domains.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="inline-flex items-center gap-1 text-xs text-[var(--text-muted)]">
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
                    className="inline-flex items-center gap-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-2 py-0.5 text-xs text-[var(--text-primary)] hover:border-[var(--accent-primary)] disabled:opacity-55"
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
            <p className="m-0 text-xs leading-relaxed text-[var(--text-muted)]">
              {analysis.reasons[0]}
            </p>
          )}
        </div>
      )}

      {analyzeError && !analyzing && (
        <p className="m-0 mt-1.5 text-xs text-[var(--status-warn)]">{analyzeError}</p>
      )}
    </div>
  );
}
