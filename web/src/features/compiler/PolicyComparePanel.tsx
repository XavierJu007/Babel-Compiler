import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  Check,
  ClipboardCopy,
  GitCompare,
  Play,
  Settings,
  Sparkles,
  Square,
  Terminal,
  Trash2,
} from 'lucide-react';
import { apiClient, BabelApiError, countCodePoints } from '../../api/client';
import type { CompileReq, CompileResp, HealthResponse, ValidationMode } from '../../api/types';
import CompileInsightBar, {
  estimateTokensQuick,
  predictCompileRoute,
} from '../../components/compiler/CompileInsightBar';
import Button from '../../components/ui/Button';
import DiffViewer from '../../components/ui/DiffViewer';
import StatusTag, { type StatusTone } from '../../components/ui/StatusTag';
import { useToast } from '../../components/ui/ToastProvider';
import { useDrafts } from '../../runtime/DraftsContext';
import { formatExactTokens, formatSignedUsd } from '../../shared/formatting/tokens';

export type CompareStrategyId = 'local_fast' | 'auto' | 'rewrite' | 'deep';

export interface CompareStrategyOption {
  id: CompareStrategyId;
  shortLabel: string;
  label: string;
  description: string;
  usesLlm: boolean;
  buildRequest: (base: Omit<CompileReq, 'strategy'>) => CompileReq;
}

export const COMPARE_STRATEGY_OPTIONS: CompareStrategyOption[] = [
  {
    id: 'local_fast',
    shortLabel: '无损本地极速',
    label: 'local_fast · 无损本地极速 (<1ms)',
    description: '零 LLM 调用，仅执行本地确定性压缩，未配置 API Key 也可运行',
    usesLlm: false,
    buildRequest: (base) => ({
      ...base,
      strategy: 'local_fast',
      parallel_chunks: false,
      verify: true,
      strict_gate: true,
    }),
  },
  {
    id: 'auto',
    shortLabel: '智能混合',
    label: 'auto · 智能混合 (推荐)',
    description: '短文本/结构化走本地快路径，长自然语言自动启用 LLM 语义编译与严格门禁',
    usesLlm: true,
    buildRequest: (base) => ({
      ...base,
      strategy: 'auto',
      parallel_chunks: true,
      verify: true,
      strict_gate: true,
      auto_repair_literals: true,
    }),
  },
  {
    id: 'rewrite',
    shortLabel: '轻量语义改写',
    label: 'rewrite · 语义改写 (轻量直出)',
    description: '调用编译模型单段语义重写，跳过严格校验门禁以评估更低延迟上限',
    usesLlm: true,
    buildRequest: (base) => ({
      ...base,
      strategy: 'deep',
      parallel_chunks: false,
      verify: false,
      strict_gate: false,
      auto_repair_literals: true,
    }),
  },
  {
    id: 'deep',
    shortLabel: '深度语义编译',
    label: 'deep · 深度语义 (并行 + 严格门禁)',
    description: '全量 LLM 语义图编译，启用分段并行与严格语义等价门禁',
    usesLlm: true,
    buildRequest: (base) => ({
      ...base,
      strategy: 'deep',
      parallel_chunks: true,
      verify: true,
      strict_gate: true,
      auto_repair_literals: true,
    }),
  },
];

const STRATEGY_BY_ID: Record<CompareStrategyId, CompareStrategyOption> = {
  local_fast: COMPARE_STRATEGY_OPTIONS[0],
  auto: COMPARE_STRATEGY_OPTIONS[1],
  rewrite: COMPARE_STRATEGY_OPTIONS[2],
  deep: COMPARE_STRATEGY_OPTIONS[3],
};

const RESULT_STRATEGY_LABELS: Record<string, string> = {
  local_fast: '本地无损 (<1ms)',
  passthrough: '原文直通 (<1ms)',
  llm_parallel: '分段并行编译',
  llm_compile: '语义编译',
};

const DEFAULT_BENCHMARK_USD_PER_1M = 3.0;

interface CompareSideResult {
  strategyId: CompareStrategyId;
  resp: CompileResp | null;
  error: string;
  missingKey: boolean;
  rejected: boolean;
  clientElapsedMs: number;
}

type CompareOutputView = 'side-by-side' | 'diff-ab' | 'diff-orig';

export interface PolicyComparePanelProps {
  health: HealthResponse | null;
  isOffline: boolean;
  profileName: string;
  onApplySuggestedDomain: (name: string) => void;
  onClearWorkspace: () => void;
  onOpenSettings: () => void;
  textareaRef?: React.RefObject<HTMLTextAreaElement | null>;
}

function isAbortError(err: unknown): boolean {
  if (err instanceof DOMException && err.name === 'AbortError') return true;
  if (err instanceof Error && err.name === 'AbortError') return true;
  return false;
}

function isMissingApiKeyError(err: unknown): boolean {
  const msg = err instanceof Error ? String(err.message || '') : String(err || '');
  if (err instanceof BabelApiError && err.status !== 400 && err.status !== 502) {
    return false;
  }
  return (
    /^当前配置方案 \[[^\r\n]*\] 未设置 API Key$/.test(msg) ||
    /未设置\s*API\s*Key/i.test(msg) ||
    /missing\s*api\s*key/i.test(msg) ||
    /api\s*key\s*(?:is\s*)?(?:missing|required|not\s*configured)/i.test(msg)
  );
}

function validationStatusMeta(resp: CompileResp | null, rejected: boolean): { tone: StatusTone; label: string } {
  const status = String(resp?.validation?.status || '').toLowerCase();
  if (rejected || status === 'failed') {
    return { tone: 'error', label: '校验未通过（未采纳）' };
  }
  if (status === 'error') {
    return { tone: 'error', label: '校验异常（未采纳）' };
  }
  if (status === 'passed') {
    return { tone: 'ok', label: '校验通过' };
  }
  return { tone: 'neutral', label: '未校验' };
}

function extractMetrics(side: CompareSideResult | null): {
  hasResult: boolean;
  origTok: number;
  compTok: number;
  rawDeltaTok: number;
  effectiveSavedTok: number;
  effectiveSavedPct: number;
  latencyMs: number;
  rejected: boolean;
} {
  if (!side || !side.resp) {
    return {
      hasResult: false,
      origTok: 0,
      compTok: 0,
      rawDeltaTok: 0,
      effectiveSavedTok: 0,
      effectiveSavedPct: 0,
      latencyMs: side?.clientElapsedMs ?? 0,
      rejected: Boolean(side?.rejected),
    };
  }
  const validationStatus = String(side.resp.validation?.status || '').toLowerCase();
  const rejected = side.rejected || validationStatus === 'failed' || validationStatus === 'error';
  const origTok = Math.max(0, Number(side.resp.stats?.original_tokens) || 0);
  const compTok = Math.max(0, Number(side.resp.stats?.compiled_tokens) || 0);
  const rawDeltaTok = origTok - compTok;
  const effectiveSavedTok = rejected ? 0 : Math.max(0, rawDeltaTok);
  const effectiveSavedPct = !rejected && origTok > 0 ? (effectiveSavedTok / origTok) * 100 : 0;
  const latencyMs =
    typeof side.resp.elapsed_ms === 'number' && Number.isFinite(side.resp.elapsed_ms)
      ? Math.max(0, side.resp.elapsed_ms)
      : side.clientElapsedMs;
  return {
    hasResult: true,
    origTok,
    compTok,
    rawDeltaTok,
    effectiveSavedTok,
    effectiveSavedPct,
    latencyMs,
    rejected,
  };
}

function formatLatencyMs(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return '—';
  if (ms === 0) return '<1 ms';
  return `${Math.round(ms)} ms`;
}

function settleCompareSide(
  strategyId: CompareStrategyId,
  settled: PromiseSettledResult<{ resp: CompileResp; elapsedMs: number }>,
  fallbackElapsedMs: number,
): CompareSideResult {
  if (settled.status === 'fulfilled') {
    const resp = settled.value.resp;
    const vStatus = String(resp.validation?.status || '').toLowerCase();
    const rejected = vStatus === 'failed' || vStatus === 'error';
    return {
      strategyId,
      resp,
      error: rejected ? resp.reason || resp.validation?.issues?.[0] || '语义等价校验未通过' : '',
      missingKey: false,
      rejected,
      clientElapsedMs: settled.value.elapsedMs,
    };
  }

  const err = settled.reason;
  const apiErr = err instanceof BabelApiError ? err : null;
  const errData = apiErr?.data as Partial<CompileResp> | undefined;
  const missingKey = isMissingApiKeyError(err);
  const rejected = apiErr?.status === 422 || apiErr?.validation?.status === 'failed';

  if (errData?.compiled && errData.stats) {
    const rejectedResp: CompileResp = {
      compiled: errData.compiled,
      dialect: errData.dialect || 'babel',
      cache_hit: Boolean(errData.cache_hit),
      strategy: errData.strategy,
      reason: err instanceof Error ? err.message : undefined,
      elapsed_ms: typeof errData.elapsed_ms === 'number' ? errData.elapsed_ms : fallbackElapsedMs,
      validation: apiErr?.validation ??
        errData.validation ?? {
          status: rejected ? 'failed' : 'error',
          method: 'none',
          policy_version: 'semantic-gate-v2',
          issues: [],
        },
      stats: errData.stats,
    };
    return {
      strategyId,
      resp: rejectedResp,
      error: err instanceof Error ? err.message : '编译请求失败',
      missingKey,
      rejected: true,
      clientElapsedMs: fallbackElapsedMs,
    };
  }

  return {
    strategyId,
    resp: null,
    error: err instanceof Error ? err.message : '编译模拟请求失败',
    missingKey,
    rejected,
    clientElapsedMs: fallbackElapsedMs,
  };
}

export default function PolicyComparePanel({
  health,
  isOffline,
  profileName,
  onApplySuggestedDomain,
  onClearWorkspace,
  onOpenSettings,
  textareaRef,
}: PolicyComparePanelProps) {
  const { pushToast } = useToast();
  const drafts = useDrafts();
  const { compiler } = drafts;

  const [leftStrategy, setLeftStrategy] = useState<CompareStrategyId>('local_fast');
  const [rightStrategy, setRightStrategy] = useState<CompareStrategyId>('auto');
  const [noCache, setNoCache] = useState(false);
  const [running, setRunning] = useState(false);
  const [outputView, setOutputView] = useState<CompareOutputView>('side-by-side');
  const [origDiffSide, setOrigDiffSide] = useState<'A' | 'B'>('B');
  const [copiedSide, setCopiedSide] = useState<'A' | 'B' | null>(null);
  const [comparedText, setComparedText] = useState('');
  const [sideA, setSideA] = useState<CompareSideResult | null>(null);
  const [sideB, setSideB] = useState<CompareSideResult | null>(null);

  const compareAbortRef = useRef<AbortController | null>(null);
  const compareSeqRef = useRef(0);
  const copyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      compareSeqRef.current += 1;
      compareAbortRef.current?.abort();
      compareAbortRef.current = null;
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const codePointCount = useMemo(() => countCodePoints(compiler.rawInput), [compiler.rawInput]);
  const estimatedInputTokens = useMemo(
    () => (compiler.rawInput.trim() ? estimateTokensQuick(compiler.rawInput) : 0),
    [compiler.rawInput],
  );
  const routePreview = useMemo(
    () => predictCompileRoute(compiler.rawInput, rightStrategy === 'rewrite' ? 'deep' : rightStrategy),
    [compiler.rawInput, rightStrategy],
  );

  const configuredConsumerUsdPer1M = Math.max(0, Number(health?.profile?.consumer_input_usd_per_1m) || 0);
  const effectiveConsumerUsdPer1M =
    configuredConsumerUsdPer1M > 0 ? configuredConsumerUsdPer1M : DEFAULT_BENCHMARK_USD_PER_1M;
  const pricingEstimateLabel =
    configuredConsumerUsdPer1M > 0
      ? `按配置上游单价 $${configuredConsumerUsdPer1M.toFixed(2)}/1M 估算 / 1K 请求`
      : `按默认参考单价 $${DEFAULT_BENCHMARK_USD_PER_1M.toFixed(2)}/1M 估算 / 1K 请求`;

  const handleStopCompare = useCallback(() => {
    compareSeqRef.current += 1;
    compareAbortRef.current?.abort();
    compareAbortRef.current = null;
    setRunning(false);
  }, []);

  const handleRunCompare = useCallback(async () => {
    const inputText = compiler.rawInput;
    if (!inputText.trim() || isOffline) return;

    const seq = ++compareSeqRef.current;
    compareAbortRef.current?.abort();
    const controller = new AbortController();
    compareAbortRef.current = controller;

    setRunning(true);
    setCopiedSide(null);

    const effectiveValidationMode = compiler.validationMode || undefined;
    const effectiveReader =
      effectiveValidationMode === 'blind' && compiler.readerProfile ? compiler.readerProfile : undefined;

    const baseReq: Omit<CompileReq, 'strategy'> = {
      text: inputText,
      ...(profileName ? { profile: profileName } : {}),
      domains: compiler.selectedDomains,
      ...(compiler.tokenEncoding ? { token_encoding: compiler.tokenEncoding } : {}),
      ...(effectiveValidationMode ? { validation_mode: effectiveValidationMode } : {}),
      ...(effectiveReader !== undefined ? { reader_profile: effectiveReader } : {}),
      no_cache: noCache,
    };

    const optA = STRATEGY_BY_ID[leftStrategy];
    const optB = STRATEGY_BY_ID[rightStrategy];
    const reqA = optA.buildRequest(baseReq);
    const reqB = optB.buildRequest(baseReq);

    const needsAnalyze = !compiler.analysis || compiler.analyzedText !== inputText;
    const analyzePromise = needsAnalyze
      ? apiClient
          .analyze(
            {
              text: inputText,
              ...(compiler.tokenEncoding ? { token_encoding: compiler.tokenEncoding } : {}),
              ...(profileName ? { profile: profileName } : {}),
            },
            controller.signal,
          )
          .then((res) => {
            if (seq === compareSeqRef.current && !controller.signal.aborted) {
              drafts.updateCompiler({ analysis: res, analyzedText: inputText, analyzeError: '' });
            }
          })
          .catch(() => {
            // Non-blocking: comparison results remain authoritative even if analyze fails.
          })
      : Promise.resolve();

    const startedAt = Date.now();
    const runSingle = async (req: CompileReq) => {
      const t0 = Date.now();
      const resp = await apiClient.compile(req, controller.signal);
      return { resp, elapsedMs: Math.max(0, Date.now() - t0) };
    };

    try {
      const [settledA, settledB] = await Promise.all([
        Promise.allSettled([runSingle(reqA), runSingle(reqB)]),
        analyzePromise,
      ]).then(([pair]) => pair);

      if (seq !== compareSeqRef.current || controller.signal.aborted) return;

      const abortedA = settledA.status === 'rejected' && isAbortError(settledA.reason);
      const abortedB = settledB.status === 'rejected' && isAbortError(settledB.reason);
      if (abortedA && abortedB) return;

      const fallbackMs = Math.max(0, Date.now() - startedAt);
      const nextA = settleCompareSide(leftStrategy, settledA, fallbackMs);
      const nextB = settleCompareSide(rightStrategy, settledB, fallbackMs);

      setComparedText(inputText);
      setSideA(nextA);
      setSideB(nextB);
    } finally {
      if (seq === compareSeqRef.current) {
        compareAbortRef.current = null;
        setRunning(false);
      }
    }
  }, [
    compiler.analysis,
    compiler.analyzedText,
    compiler.rawInput,
    compiler.readerProfile,
    compiler.selectedDomains,
    compiler.tokenEncoding,
    compiler.validationMode,
    drafts,
    isOffline,
    leftStrategy,
    noCache,
    profileName,
    rightStrategy,
  ]);

  const handleCopySide = async (slot: 'A' | 'B', text: string) => {
    if (!text) return;
    try {
      if (!navigator.clipboard?.writeText) {
        throw new Error('clipboard_unavailable');
      }
      await navigator.clipboard.writeText(text);
      setCopiedSide(slot);
      pushToast({
        tone: 'ok',
        title: `已复制策略 ${slot} 输出`,
        description: `${countCodePoints(text)} 字`,
      });
      if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopiedSide(null);
      }, 1500);
    } catch {
      setCopiedSide(null);
      pushToast({
        tone: 'error',
        title: '复制失败',
        description: '当前环境不支持剪贴板写入，请手动选中文本复制。',
      });
    }
  };

  const metricsA = useMemo(() => extractMetrics(sideA), [sideA]);
  const metricsB = useMemo(() => extractMetrics(sideB), [sideB]);

  const projectedUsdA = (metricsA.effectiveSavedTok * 1000 * effectiveConsumerUsdPer1M) / 1_000_000;
  const projectedUsdB = (metricsB.effectiveSavedTok * 1000 * effectiveConsumerUsdPer1M) / 1_000_000;
  const bothSucceeded = Boolean(sideA?.resp && sideB?.resp);
  const deltaSavedBMinusA = metricsB.effectiveSavedTok - metricsA.effectiveSavedTok;
  const deltaPctBMinusA = metricsB.effectiveSavedPct - metricsA.effectiveSavedPct;
  const deltaUsdBMinusA = projectedUsdB - projectedUsdA;
  const deltaLatencyBMinusA = metricsB.latencyMs - metricsA.latencyMs;

  const isStaleResults = Boolean((sideA || sideB) && comparedText && comparedText !== compiler.rawInput);
  const optA = STRATEGY_BY_ID[sideA?.strategyId ?? leftStrategy];
  const optB = STRATEGY_BY_ID[sideB?.strategyId ?? rightStrategy];

  const renderSideCard = (
    slot: 'A' | 'B',
    side: CompareSideResult | null,
    selectedId: CompareStrategyId,
    metrics: ReturnType<typeof extractMetrics>,
    projectedUsd: number,
  ) => {
    const opt = STRATEGY_BY_ID[side?.strategyId ?? selectedId];
    const vMeta = side?.resp ? validationStatusMeta(side.resp, side.rejected) : null;
    const outputText = side?.resp?.compiled ?? '';
    const hasOutput = Boolean(side?.resp);

    return (
      <section
        data-testid={`compare-side-${slot.toLowerCase()}`}
        aria-label={`策略 ${slot} 对比结果`}
        className="babel-hairline-panel flex flex-col overflow-hidden"
      >
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-xs font-semibold text-[var(--accent-cyan)]">策略 {slot}</span>
            <span className="text-xs font-semibold text-[var(--text-primary)]">{opt.shortLabel}</span>
            {side?.resp?.cache_hit && <StatusTag tone="cache" label="CACHE HIT" />}
            {side?.resp?.strategy && (
              <StatusTag
                tone="neutral"
                label={RESULT_STRATEGY_LABELS[side.resp.strategy] || side.resp.strategy}
              />
            )}
            {typeof side?.resp?.total_chunks === 'number' && side.resp.total_chunks > 0 && (
              <StatusTag
                tone={(side.resp.fallback_chunks ?? 0) > 0 ? 'warn' : 'ok'}
                label={`分块 ${side.resp.adopted_chunks ?? 0}/${side.resp.total_chunks}`}
              />
            )}
            {vMeta && <StatusTag tone={vMeta.tone} label={vMeta.label} />}
          </div>
          <Button
            size="sm"
            variant="secondary"
            disabled={!outputText}
            onClick={() => void handleCopySide(slot, outputText)}
          >
            {copiedSide === slot ? (
              <Check className="h-3.5 w-3.5 text-[var(--status-ok)]" aria-hidden="true" />
            ) : (
              <ClipboardCopy className="h-3.5 w-3.5" aria-hidden="true" />
            )}
            <span>{copiedSide === slot ? '已复制' : '复制'}</span>
          </Button>
        </div>

        <div className="flex flex-1 flex-col space-y-3 p-3">
          {!side ? (
            <div className="rounded-[4px] border border-dashed border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-6 text-center text-xs text-[var(--text-muted)]">
              选择策略后点击「并行模拟对比」查看 {opt.shortLabel} 的 Token 节省、延迟与输出对比。
            </div>
          ) : !hasOutput ? (
            <div
              role="alert"
              data-testid={`compare-side-${slot.toLowerCase()}-error`}
              className="space-y-2.5 rounded-[4px] border border-[var(--status-warn)]/50 bg-[var(--status-warn-tint)] p-3 text-xs"
            >
              <div className="flex items-start gap-2 text-[var(--status-warn)]">
                <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
                <div className="space-y-1">
                  <div className="font-semibold text-[var(--text-primary)]">
                    {side.missingKey ? '未配置编译模型 API Key' : `策略 ${slot} 执行失败`}
                  </div>
                  <p className="m-0 leading-relaxed text-[var(--text-secondary)]">
                    {side.missingKey
                      ? '当前配置方案尚未填写编译模型 API Key，因此 LLM 策略无法运行；无损本地策略仍可独立展示结果。'
                      : side.error}
                  </p>
                  {side.missingKey && side.error && (
                    <p className="m-0 font-mono text-xs text-[var(--text-muted)]">{side.error}</p>
                  )}
                </div>
              </div>
              {side.missingKey && (
                <div className="flex flex-wrap items-center gap-2 pt-0.5">
                  <Button size="sm" variant="primary" onClick={onOpenSettings}>
                    <Settings className="h-3.5 w-3.5" aria-hidden="true" />
                    <span>前往配置 API Key</span>
                  </Button>
                </div>
              )}
            </div>
          ) : (
            <>
              <div className="grid grid-cols-2 gap-2.5 rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-2.5 font-mono text-xs tabular-nums sm:grid-cols-4">
                <div>
                  <div className="text-xs text-[var(--text-muted)]">
                    {metrics.rejected ? '原文 / 候选' : 'Token 变化'}
                  </div>
                  <div className="mt-0.5 text-[var(--text-primary)]">
                    {metrics.rejected
                      ? `${metrics.origTok} / 候选 ${metrics.compTok}`
                      : `${metrics.origTok} → ${metrics.compTok}`}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">节省 Token</div>
                  <div
                    className={`mt-0.5 font-semibold ${
                      metrics.rejected
                        ? 'text-[var(--text-muted)]'
                        : metrics.effectiveSavedTok > 0
                          ? 'text-[var(--status-ok)]'
                          : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {metrics.rejected
                      ? '0 tok（未采纳）'
                      : metrics.effectiveSavedTok > 0
                        ? `-${formatExactTokens(metrics.effectiveSavedTok)} tok (${metrics.effectiveSavedPct.toFixed(1)}%)`
                        : '0 tok (0.0%)'}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">延迟</div>
                  <div className="mt-0.5 text-[var(--text-primary)]">{formatLatencyMs(metrics.latencyMs)}</div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">估算 / 1K 请求</div>
                  <div
                    className={`mt-0.5 font-semibold ${
                      projectedUsd > 0 ? 'text-[var(--accent-cyan)]' : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {formatSignedUsd(projectedUsd)}
                  </div>
                </div>
              </div>

              {side.rejected && side.error && (
                <div className="rounded-[4px] border border-[var(--status-error)]/40 bg-[var(--status-error-tint)] px-2.5 py-1.5 text-xs text-[var(--status-error)]">
                  {side.error}
                </div>
              )}

              {outputView === 'side-by-side' && (
                <textarea
                  readOnly
                  aria-label={`策略 ${slot} 编译输出`}
                  value={outputText}
                  rows={12}
                  className="min-h-[220px] w-full flex-1 resize-y rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)]"
                />
              )}
            </>
          )}
        </div>
      </section>
    );
  };

  return (
    <div data-testid="policy-compare-panel" className="space-y-4">
      {/* Shared Prompt Input & Strategy Selector Bar */}
      <section className="babel-hairline-panel overflow-hidden" aria-label="双策略对比原文与参数">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
          <div className="flex flex-wrap items-center gap-2">
            <Terminal className="h-3.5 w-3.5 text-[var(--accent-cyan)]" aria-hidden="true" />
            <label htmlFor="compiler-compare-input" className="text-xs font-semibold text-[var(--text-primary)]">
              待对比原文 Prompt
            </label>
            <span
              data-testid="compare-codepoint-counter"
              className="font-mono text-xs text-[var(--text-muted)] tabular-nums"
            >
              {codePointCount} 字 ·{' '}
              {compiler.analysis && compiler.analyzedText === compiler.rawInput && compiler.rawInput.trim()
                ? `${compiler.analysis.original_tokens} tok`
                : `~${estimatedInputTokens} tok`}
            </span>
          </div>
          <div className="flex items-center gap-1.5">
            <Button
              size="sm"
              variant="ghost"
              disabled={!compiler.rawInput && !sideA && !sideB}
              onClick={() => {
                handleStopCompare();
                setSideA(null);
                setSideB(null);
                setComparedText('');
                onClearWorkspace();
              }}
            >
              <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
              <span>清空</span>
            </Button>
          </div>
        </div>

        <div className="space-y-3 p-3">
          <CompileInsightBar
            analysis={compiler.analysis}
            analyzing={compiler.analyzing}
            analyzeError={compiler.analyzeError}
            routePreview={routePreview}
            selectedDomains={compiler.selectedDomains}
            onApplyDomain={onApplySuggestedDomain}
          />

          <textarea
            id="compiler-compare-input"
            ref={textareaRef}
            value={compiler.rawInput}
            onChange={(e) => {
              if (running) {
                handleStopCompare();
              }
              drafts.setCompilerInput(e.target.value);
            }}
            onKeyDown={(e) => {
              if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
                e.preventDefault();
                void handleRunCompare();
              }
            }}
            rows={8}
            placeholder="在此输入或粘贴待对比的 Prompt（或从请求检查器一键载入，按 ⌘+Enter / Ctrl+Enter 并行模拟对比）……"
            className="min-h-[168px] w-full resize-y rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
          />

          {/* Strategy A vs Strategy B + Encoding / Validation selectors */}
          <div className="grid grid-cols-1 gap-3 border-t border-[var(--border-subtle)] pt-3 md:grid-cols-2 lg:grid-cols-4">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-secondary)]">左侧策略 A</span>
              <select
                aria-label="左侧策略 A"
                value={leftStrategy}
                onChange={(e) => setLeftStrategy(e.target.value as CompareStrategyId)}
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
              >
                {COMPARE_STRATEGY_OPTIONS.map((opt) => (
                  <option key={opt.id} value={opt.id}>
                    {opt.label}
                  </option>
                ))}
              </select>
              <span className="block text-xs text-[var(--text-muted)]">{STRATEGY_BY_ID[leftStrategy].description}</span>
            </label>

            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-secondary)]">右侧策略 B</span>
              <select
                aria-label="右侧策略 B"
                value={rightStrategy}
                onChange={(e) => setRightStrategy(e.target.value as CompareStrategyId)}
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
              >
                {COMPARE_STRATEGY_OPTIONS.map((opt) => (
                  <option key={opt.id} value={opt.id}>
                    {opt.label}
                  </option>
                ))}
              </select>
              <span className="block text-xs text-[var(--text-muted)]">
                {STRATEGY_BY_ID[rightStrategy].description}
              </span>
            </label>

            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-secondary)]">校验模式</span>
              <select
                aria-label="对比校验模式"
                value={compiler.validationMode}
                onChange={(e) =>
                  drafts.updateCompiler({ validationMode: e.target.value as '' | ValidationMode })
                }
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
              >
                <option value="">继承方案</option>
                <option value="compare">compare · 原文对照</option>
                <option value="blind">blind · 独立盲读对照</option>
              </select>
            </label>

            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-secondary)]">Token 编码</span>
              <select
                aria-label="对比 Token 编码"
                value={compiler.tokenEncoding}
                onChange={(e) => drafts.updateCompiler({ tokenEncoding: e.target.value })}
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
              >
                <option value="">继承方案</option>
                <option value="estimate">estimate · 启发式估算</option>
                <option value="cl100k_base">cl100k_base · 精确文本计数</option>
                <option value="o200k_base">o200k_base · 精确文本计数</option>
              </select>
            </label>
          </div>
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
          <div className="flex flex-wrap items-center gap-3 text-xs text-[var(--text-secondary)]">
            <label className="inline-flex items-center gap-1.5">
              <input
                type="checkbox"
                checked={noCache}
                onChange={(e) => setNoCache(e.target.checked)}
                className="h-3.5 w-3.5 accent-[var(--accent-primary)]"
              />
              <span>跳过编译缓存 (测算冷启动耗时)</span>
            </label>
            <span className="font-mono text-xs text-[var(--text-muted)]">{pricingEstimateLabel}</span>
          </div>

          <div className="flex items-center gap-2">
            {running && (
              <Button size="sm" variant="danger" onClick={handleStopCompare}>
                <Square className="h-3 w-3" aria-hidden="true" />
                <span>停止对比</span>
              </Button>
            )}
            <Button
              size="sm"
              variant="primary"
              disabled={isOffline || !compiler.rawInput.trim() || running}
              loading={running}
              onClick={() => void handleRunCompare()}
            >
              <Play className="h-3.5 w-3.5" aria-hidden="true" />
              <span>{running ? '并行模拟中…' : '并行模拟对比'}</span>
            </Button>
          </div>
        </div>
      </section>

      {isStaleResults && (
        <div
          role="status"
          className="rounded-[4px] border border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] px-3 py-2 text-xs text-[var(--status-warn)]"
        >
          原文已修改，下方结果基于修改前的提示词生成，请点击「并行模拟对比」刷新。
        </div>
      )}

      {/* Delta Summary Banner & Output View Switcher */}
      {(sideA || sideB) && (
        <div
          data-testid="compare-delta-bar"
          className="babel-hairline-panel flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5"
        >
          <div className="flex flex-wrap items-center gap-3 font-mono text-xs tabular-nums">
            <Sparkles className="h-3.5 w-3.5 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
            {bothSucceeded ? (
              <>
                <span className="text-[var(--text-primary)]">
                  策略 B ({optB.shortLabel}) vs 策略 A ({optA.shortLabel})：
                </span>
                <span
                  className={
                    deltaSavedBMinusA > 0
                      ? 'font-semibold text-[var(--status-ok)]'
                      : deltaSavedBMinusA < 0
                        ? 'font-semibold text-[var(--status-warn)]'
                        : 'text-[var(--text-secondary)]'
                  }
                >
                  {deltaSavedBMinusA > 0
                    ? `多省 ${formatExactTokens(deltaSavedBMinusA)} tok (+${deltaPctBMinusA.toFixed(1)}%)`
                    : deltaSavedBMinusA < 0
                      ? `少省 ${formatExactTokens(Math.abs(deltaSavedBMinusA))} tok (${deltaPctBMinusA.toFixed(1)}%)`
                      : 'Token 节省一致 (0 tok)'}
                </span>
                <span className="text-[var(--accent-cyan)]">
                  估算 / 1K 请求差额 {deltaUsdBMinusA >= 0 ? `+${formatSignedUsd(deltaUsdBMinusA)}` : formatSignedUsd(deltaUsdBMinusA)}
                </span>
                <span className="text-[var(--text-muted)]">
                  延迟差 {deltaLatencyBMinusA >= 0 ? `+${Math.round(deltaLatencyBMinusA)}` : Math.round(deltaLatencyBMinusA)} ms
                </span>
              </>
            ) : (
              <span className="text-[var(--text-secondary)]">
                单侧完成对比（另一侧已保留失败提示；可用侧结果可正常检查与复制）
              </span>
            )}
          </div>

          <div
            role="group"
            aria-label="对比输出视图切换"
            className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
          >
            {(
              [
                { id: 'side-by-side', label: '并排输出' },
                { id: 'diff-ab', label: 'A / B 差异 Diff' },
                { id: 'diff-orig', label: '与原文 Diff' },
              ] as const
            ).map((opt) => {
              const active = outputView === opt.id;
              return (
                <button
                  key={opt.id}
                  type="button"
                  aria-pressed={active}
                  onClick={() => setOutputView(opt.id)}
                  className={[
                    'rounded-[4px] border px-2.5 py-1 text-xs font-medium transition-colors',
                    active
                      ? 'border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                      : 'border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                  ].join(' ')}
                >
                  {opt.label}
                </button>
              );
            })}
          </div>
        </div>
      )}

      {/* Side-by-Side Cards */}
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {renderSideCard('A', sideA, leftStrategy, metricsA, projectedUsdA)}
        {renderSideCard('B', sideB, rightStrategy, metricsB, projectedUsdB)}
      </div>

      {/* Inline Diff between Strategy A and Strategy B */}
      {outputView === 'diff-ab' && (sideA || sideB) && (
        <section data-testid="compare-ab-diff" aria-label="策略 A 与策略 B 差异对比">
          {sideA?.resp && sideB?.resp ? (
            <DiffViewer
              original={sideA.resp.compiled}
              compiled={sideB.resp.compiled}
              originalLabel={`策略 A · ${optA.shortLabel} (${metricsA.compTok} tok)`}
              compiledLabel={`策略 B · ${optB.shortLabel} (${metricsB.compTok} tok)`}
            />
          ) : (
            <div className="babel-hairline-panel flex items-center gap-2 px-4 py-3 text-xs text-[var(--text-muted)]">
              <GitCompare className="h-4 w-4 shrink-0" aria-hidden="true" />
              <span>需要策略 A 与策略 B 均有编译输出才可展示 A / B 差异；当前可切换「并排输出」或「与原文 Diff」。</span>
            </div>
          )}
        </section>
      )}

      {/* Diff vs Original Input */}
      {outputView === 'diff-orig' && (sideA || sideB) && (
        <section data-testid="compare-orig-diff" className="space-y-2" aria-label="策略输出与原文差异对比">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs text-[var(--text-muted)]">选择与原文对比的策略输出：</span>
            <div className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5">
              {(['A', 'B'] as const).map((slot) => {
                const active = origDiffSide === slot;
                return (
                  <button
                    key={slot}
                    type="button"
                    aria-pressed={active}
                    onClick={() => setOrigDiffSide(slot)}
                    className={[
                      'rounded-[4px] border px-2.5 py-1 text-xs font-medium transition-colors',
                      active
                        ? 'border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                        : 'border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                    ].join(' ')}
                  >
                    策略 {slot}
                  </button>
                );
              })}
            </div>
          </div>
          {(origDiffSide === 'A' ? sideA?.resp : sideB?.resp) ? (
            <DiffViewer
              original={comparedText || compiler.rawInput}
              compiled={(origDiffSide === 'A' ? sideA?.resp?.compiled : sideB?.resp?.compiled) || ''}
              originalLabel="原文 Prompt"
              compiledLabel={
                origDiffSide === 'A'
                  ? `策略 A · ${optA.shortLabel}`
                  : `策略 B · ${optB.shortLabel}`
              }
            />
          ) : (
            <div className="babel-hairline-panel px-4 py-3 text-xs text-[var(--text-muted)]">
              策略 {origDiffSide} 当前无可用编译输出。
            </div>
          )}
        </section>
      )}
    </div>
  );
}
