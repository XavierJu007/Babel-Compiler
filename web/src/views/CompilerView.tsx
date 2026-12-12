import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  Check,
  ClipboardCopy,
  GitCompare,
  History,
  Play,
  RefreshCw,
  SlidersHorizontal,
  Sparkles,
  Square,
  Terminal,
  Trash2,
} from 'lucide-react';
import { AnimatePresence, motion } from 'motion/react';
import { apiClient, BabelApiError, countCodePoints } from '../api/client';
import type {
  CompileResp,
  CompileStrategy,
  DomainPack,
  PromptAnalysis,
  ValidationMode,
  ValidationResult,
} from '../api/types';
import CompileInsightBar, {
  estimateTokensQuick,
  predictCompileRoute,
} from '../components/compiler/CompileInsightBar';
import {
  CompileHistoryDrawer,
  DEMO_PROMPTS,
  LOGIC_OPERATORS,
  type CompileHistoryRecord,
} from '../components/compiler/CompilePresetsBar';
import DomainPackSelector from '../components/compiler/DomainPackSelector';
import ValidationBreakdown from '../components/compiler/ValidationBreakdown';
import CountUp from '../components/react-bits/CountUp';
import DecryptedText from '../components/react-bits/DecryptedText';
import Button from '../components/ui/Button';
import DiffViewer from '../components/ui/DiffViewer';
import StatusTag from '../components/ui/StatusTag';
import { useToast } from '../components/ui/ToastProvider';
import type { ViewProps } from './ProxyView';

export type CompilerStrategyOption = CompileStrategy | 'local_fast';

export interface CompilerViewProps extends ViewProps {
  onOpenSettings?: () => void;
}

const COMPILE_HISTORY_KEY = 'babel_compile_history_v1';
const COMPILE_HISTORY_LIMIT = 15;

const STAGE_LABELS: Record<string, string> = {
  analyzing: '结构与潜力分析中',
  generating: '流式生成巴别语',
  compiling: '语义图编译中',
  rewriting: '结构规范重写中',
  validating: '语义等价校验中',
};

const RESULT_STRATEGY_LABELS: Record<string, string> = {
  local_fast: '本地无损 (<1ms)',
  passthrough: '短文本直通 (<1ms)',
  llm_parallel: '分段并行编译',
  llm_compile: '语义编译',
};

function readLocalCompileHistory(): CompileHistoryRecord[] {
  try {
    const raw = localStorage.getItem(COMPILE_HISTORY_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    return Array.isArray(parsed) ? (parsed as CompileHistoryRecord[]) : [];
  } catch {
    return [];
  }
}

function writeLocalCompileHistory(records: CompileHistoryRecord[]): void {
  try {
    localStorage.setItem(COMPILE_HISTORY_KEY, JSON.stringify(records.slice(0, COMPILE_HISTORY_LIMIT)));
  } catch {
    // Ignore storage quota or private mode failures.
  }
}

function isMissingApiKeyError(err: unknown): boolean {
  if (!(err instanceof BabelApiError)) return false;
  if (err.status !== 400 && err.status !== 502) return false;
  const msg = String(err.message || '');
  return (
    /^当前配置方案 \[[^\r\n]*\] 未设置 API Key$/.test(msg) ||
    /未设置\s*API\s*Key/i.test(msg) ||
    /missing\s*api\s*key/i.test(msg)
  );
}

function dispatchOpenSettingsEvent(onOpenSettings?: () => void): void {
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent('babel:open-settings'));
  }
  onOpenSettings?.();
}

export default function CompilerView({ health, authRevision, onOpenSettings }: CompilerViewProps) {
  const { pushToast } = useToast();
  const [rawInput, setRawInput] = useState('');
  const [outputText, setOutputText] = useState('');
  const [strategy, setStrategy] = useState<CompilerStrategyOption>('auto');
  const [verify, setVerify] = useState(true);
  const [tokenEncoding, setTokenEncoding] = useState('');
  const [validationMode, setValidationMode] = useState<'' | ValidationMode>('');
  const [readerProfile, setReaderProfile] = useState('');
  const [selectedDomains, setSelectedDomains] = useState<string[]>([]);

  const [domainPacks, setDomainPacks] = useState<DomainPack[]>([]);
  const [domainsLoading, setDomainsLoading] = useState(false);
  const [domainWarning, setDomainWarning] = useState('');
  const [domainError, setDomainError] = useState('');

  const [analysis, setAnalysis] = useState<PromptAnalysis | null>(null);
  const [analyzing, setAnalyzing] = useState(false);
  const [analyzeError, setAnalyzeError] = useState('');

  const [compiling, setCompiling] = useState(false);
  const [stageLabel, setStageLabel] = useState('');
  const [elapsedSeconds, setElapsedSeconds] = useState(0);
  const [compileResult, setCompileResult] = useState<CompileResp | null>(null);
  const [validation, setValidation] = useState<ValidationResult | null>(null);
  const [validationDetail, setValidationDetail] = useState('');
  const [missingKeyFlag, setMissingKeyFlag] = useState(false);
  const [completionRevealSeq, setCompletionRevealSeq] = useState(0);

  const [showOperators, setShowOperators] = useState(false);
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [showDiff, setShowDiff] = useState(false);
  const [showHistory, setShowHistory] = useState(false);
  const [copied, setCopied] = useState(false);
  const [selectedPreset, setSelectedPreset] = useState<keyof typeof DEMO_PROMPTS>('sop');
  const [historyRecords, setHistoryRecords] = useState<CompileHistoryRecord[]>(readLocalCompileHistory);

  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const compileSeqRef = useRef(0);
  const compileAbortRef = useRef<AbortController | null>(null);
  const analyzeSeqRef = useRef(0);
  const analyzeAbortRef = useRef<AbortController | null>(null);
  const domainsSeqRef = useRef(0);

  const draftBufferRef = useRef('');
  const rafIdRef = useRef<number | null>(null);
  const compileStartRef = useRef(0);
  const copyTimerRef = useRef<number | null>(null);

  const profileName = health?.profile?.name || '';

  const cancelPendingRaf = useCallback(() => {
    if (rafIdRef.current !== null && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(rafIdRef.current);
    }
    rafIdRef.current = null;
  }, []);

  const flushDraftToOutput = useCallback(() => {
    cancelPendingRaf();
    setOutputText(draftBufferRef.current);
  }, [cancelPendingRaf]);

  const scheduleDraftFlush = useCallback(() => {
    if (typeof requestAnimationFrame !== 'function') {
      setOutputText(draftBufferRef.current);
      return;
    }
    if (rafIdRef.current !== null) return;
    rafIdRef.current = requestAnimationFrame(() => {
      rafIdRef.current = null;
      setOutputText(draftBufferRef.current);
    });
  }, []);

  const loadDomains = useCallback(async () => {
    const seq = ++domainsSeqRef.current;
    setDomainsLoading(true);
    setDomainError('');
    try {
      const resp = await apiClient.getDomains();
      if (seq !== domainsSeqRef.current) return;
      setDomainPacks(Array.isArray(resp.domains) ? resp.domains : []);
      setDomainWarning(resp.warning ? String(resp.warning) : '');
    } catch (err) {
      if (seq !== domainsSeqRef.current) return;
      setDomainError(err instanceof Error ? err.message : '加载领域词包失败');
    } finally {
      if (seq === domainsSeqRef.current) {
        setDomainsLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadDomains();
  }, [loadDomains, authRevision]);

  const abortActiveCompile = useCallback(
    (clearOutput = false, notice = '') => {
      const wasActive = compiling || compileAbortRef.current !== null;
      compileSeqRef.current += 1;
      if (compileAbortRef.current) {
        compileAbortRef.current.abort();
        compileAbortRef.current = null;
      }
      cancelPendingRaf();
      setCompiling(false);
      setStageLabel('');
      setElapsedSeconds(0);

      if (clearOutput) {
        draftBufferRef.current = '';
        setOutputText('');
        setCompileResult(null);
        setShowDiff(false);
      }
      if (wasActive || notice) {
        setValidation(
          notice
            ? {
                status: 'not_run',
                method: 'none',
                policy_version: 'semantic-gate-v2',
                issues: [notice],
              }
            : null,
        );
        setValidationDetail('');
        setMissingKeyFlag(false);
      }
    },
    [cancelPendingRaf, compiling],
  );

  useEffect(() => {
    return () => {
      compileSeqRef.current += 1;
      compileAbortRef.current?.abort();
      analyzeSeqRef.current += 1;
      analyzeAbortRef.current?.abort();
      cancelPendingRaf();
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, [cancelPendingRaf]);

  useEffect(() => {
    if (!compiling) return undefined;
    const timer = window.setInterval(() => {
      setElapsedSeconds(Math.max(0, (Date.now() - compileStartRef.current) / 1000));
    }, 100);
    return () => window.clearInterval(timer);
  }, [compiling]);

  const runAnalyze = useCallback(
    async (text: string) => {
      const trimmed = text.trim();
      const seq = ++analyzeSeqRef.current;
      analyzeAbortRef.current?.abort();
      if (!trimmed) {
        analyzeAbortRef.current = null;
        setAnalysis(null);
        setAnalyzing(false);
        setAnalyzeError('');
        return;
      }
      const controller = new AbortController();
      analyzeAbortRef.current = controller;
      setAnalyzing(true);
      setAnalyzeError('');
      try {
        const res = await apiClient.analyze(
          {
            text,
            ...(tokenEncoding ? { token_encoding: tokenEncoding } : {}),
            ...(profileName ? { profile: profileName } : {}),
          },
          controller.signal,
        );
        if (seq !== analyzeSeqRef.current) return;
        setAnalysis(res);
      } catch (err) {
        if (seq !== analyzeSeqRef.current) return;
        if (err instanceof DOMException && err.name === 'AbortError') return;
        if (err instanceof Error && err.name === 'AbortError') return;
        setAnalyzeError(err instanceof Error ? err.message : '潜力分析失败');
      } finally {
        if (seq === analyzeSeqRef.current) {
          setAnalyzing(false);
        }
      }
    },
    [profileName, tokenEncoding],
  );

  useEffect(() => {
    if (!rawInput.trim()) {
      analyzeSeqRef.current += 1;
      analyzeAbortRef.current?.abort();
      setAnalysis(null);
      setAnalyzing(false);
      setAnalyzeError('');
      return undefined;
    }
    const timer = window.setTimeout(() => {
      void runAnalyze(rawInput);
    }, 280);
    return () => window.clearTimeout(timer);
  }, [rawInput, runAnalyze]);

  const codePointCount = useMemo(() => countCodePoints(rawInput), [rawInput]);
  const estimatedInputTokens = useMemo(() => (rawInput.trim() ? estimateTokensQuick(rawInput) : 0), [rawInput]);
  const routePreview = useMemo(() => predictCompileRoute(rawInput, strategy), [rawInput, strategy]);

  const handleInputChange = (nextText: string) => {
    if (compiling) {
      abortActiveCompile(false, '输入已更改，已自动中止当前编译，请重新编译。');
    } else if (compileResult) {
      setValidation({
        status: 'not_run',
        method: 'none',
        policy_version: 'semantic-gate-v2',
        issues: ['原文已更改，当前结果可能已过期，请重新编译。'],
      });
    }
    setRawInput(nextText);
  };

  const handleStrategyChange = (nextStrategy: CompilerStrategyOption) => {
    if (compiling) {
      abortActiveCompile(false, '编译策略已切换，已自动中止当前编译。');
    }
    setStrategy(nextStrategy);
  };

  const handleVerifyChange = (nextVerify: boolean) => {
    if (compiling) {
      abortActiveCompile(false, '校验开关已切换，已自动中止当前编译。');
    }
    setVerify(nextVerify);
  };

  const handleToggleDomain = (name: string) => {
    if (name === 'common') return;
    if (compiling) {
      abortActiveCompile(false, '领域词包已修改，已自动中止当前编译。');
    }
    setSelectedDomains((prev) => (prev.includes(name) ? prev.filter((item) => item !== name) : [...prev, name]));
  };

  const handleApplySuggestedDomain = (name: string) => {
    if (!name || name === 'common') return;
    if (!domainPacks.some((pack) => pack.name === name)) return;
    if (compiling) {
      abortActiveCompile(false, '已应用推荐领域，已中止进行中的编译。');
    }
    setSelectedDomains((prev) => (prev.includes(name) ? prev : [...prev, name]));
  };

  const handleInsertOperator = (sym: string) => {
    const el = textareaRef.current;
    if (!el) {
      handleInputChange(rawInput + sym);
      return;
    }
    const start = el.selectionStart ?? rawInput.length;
    const end = el.selectionEnd ?? rawInput.length;
    const updated = rawInput.slice(0, start) + sym + rawInput.slice(end);
    handleInputChange(updated);
    window.requestAnimationFrame?.(() => {
      el.focus();
      el.setSelectionRange(start + sym.length, start + sym.length);
    });
  };

  const handleRunCompile = useCallback(
    async (noCache = false) => {
      if (!rawInput.trim()) return;

      const seq = ++compileSeqRef.current;
      compileAbortRef.current?.abort();
      const controller = new AbortController();
      compileAbortRef.current = controller;

      cancelPendingRaf();
      draftBufferRef.current = '';
      setOutputText('');
      setCompileResult(null);
      setValidation(null);
      setValidationDetail('');
      setMissingKeyFlag(false);
      setShowDiff(false);
      setCopied(false);

      compileStartRef.current = Date.now();
      setElapsedSeconds(0);
      setStageLabel('准备编译上下文');
      setCompiling(true);

      const effectiveValidationMode = validationMode || undefined;
      const effectiveReader =
        effectiveValidationMode === 'blind' && readerProfile ? readerProfile : undefined;

      try {
        const resp = await apiClient.compileStream(
          {
            text: rawInput,
            ...(profileName ? { profile: profileName } : {}),
            domains: selectedDomains,
            strategy,
            parallel_chunks: strategy !== 'local' && strategy !== 'local_fast',
            ...(tokenEncoding ? { token_encoding: tokenEncoding } : {}),
            ...(effectiveValidationMode ? { validation_mode: effectiveValidationMode } : {}),
            ...(effectiveReader !== undefined ? { reader_profile: effectiveReader } : {}),
            verify,
            strict_gate: verify,
            no_cache: noCache,
          },
          {
            onStage: (stage, meta) => {
              if (seq !== compileSeqRef.current) return;
              if (stage === 'generating' && meta.chunk_total && meta.chunk_total > 1) {
                setStageLabel(`并行编译中 (${meta.chunk_done ?? 0}/${meta.chunk_total} 块)`);
              } else {
                setStageLabel(STAGE_LABELS[stage] || stage || '处理中');
              }
            },
            onDelta: (chunk, reset) => {
              if (seq !== compileSeqRef.current) return;
              if (reset) {
                draftBufferRef.current = chunk;
                flushDraftToOutput();
              } else if (chunk) {
                draftBufferRef.current += chunk;
                scheduleDraftFlush();
              }
            },
          },
          controller.signal,
        );

        if (seq !== compileSeqRef.current) return;
        cancelPendingRaf();

        const finalCompiled = resp.compiled || draftBufferRef.current;
        draftBufferRef.current = finalCompiled;
        setOutputText(finalCompiled);
        setCompileResult(resp);
        setValidation(resp.validation);
        setValidationDetail(resp.reason || '');
        setCompletionRevealSeq((prev) => prev + 1);

        if (finalCompiled.trim() && resp.validation?.status !== 'failed' && resp.validation?.status !== 'error') {
          const now = new Date();
          const ts = `${String(now.getHours()).padStart(2, '0')}:${String(now.getMinutes()).padStart(2, '0')}`;
          const nextRecord: CompileHistoryRecord = {
            ts,
            strategy: resp.strategy || strategy,
            text: rawInput,
            compiled: finalCompiled,
            origTok: resp.stats?.original_tokens,
            compTok: resp.stats?.compiled_tokens,
            elapsedMs: resp.elapsed_ms,
            validationStatus: resp.validation?.status,
          };
          setHistoryRecords((prev) => {
            const deduped = prev.filter(
              (item) =>
                !(
                  item.text === nextRecord.text &&
                  item.compiled === nextRecord.compiled &&
                  item.strategy === nextRecord.strategy
                ),
            );
            const updated = [nextRecord, ...deduped].slice(0, COMPILE_HISTORY_LIMIT);
            writeLocalCompileHistory(updated);
            return updated;
          });
        }
      } catch (err) {
        if (seq !== compileSeqRef.current) return;
        if (err instanceof DOMException && err.name === 'AbortError') return;
        if (err instanceof Error && err.name === 'AbortError') return;

        cancelPendingRaf();
        const apiErr = err instanceof BabelApiError ? err : null;
        const errData = apiErr?.data as Partial<CompileResp> | undefined;

        if (errData?.compiled) {
          draftBufferRef.current = errData.compiled;
          setOutputText(errData.compiled);
          setCompileResult(errData as CompileResp);
        }

        const fallbackValidation: ValidationResult = apiErr?.validation ?? {
          status: apiErr?.status === 422 ? 'failed' : 'error',
          method: 'none',
          policy_version: 'semantic-gate-v2',
          issues: [],
        };
        setValidation(fallbackValidation);
        setValidationDetail(err instanceof Error ? err.message : '编译请求失败');

        if (isMissingApiKeyError(err)) {
          setMissingKeyFlag(true);
          dispatchOpenSettingsEvent(onOpenSettings);
        }
      } finally {
        if (seq === compileSeqRef.current) {
          compileAbortRef.current = null;
          setCompiling(false);
          setStageLabel('');
        }
      }
    },
    [
      cancelPendingRaf,
      flushDraftToOutput,
      onOpenSettings,
      profileName,
      rawInput,
      readerProfile,
      scheduleDraftFlush,
      selectedDomains,
      strategy,
      tokenEncoding,
      validationMode,
      verify,
    ],
  );

  const handleStopCompile = () => {
    abortActiveCompile(true, '已手动停止本次编译并清空暂存草稿。');
  };

  const handleClearInput = () => {
    if (compiling) {
      abortActiveCompile(true);
    } else {
      draftBufferRef.current = '';
      setOutputText('');
      setCompileResult(null);
      setValidation(null);
      setValidationDetail('');
      setMissingKeyFlag(false);
      setShowDiff(false);
    }
    setRawInput('');
    setAnalysis(null);
    setAnalyzeError('');
  };

  const handleCopyOutput = async () => {
    if (!outputText) return;
    try {
      if (!navigator.clipboard?.writeText) {
        throw new Error('clipboard_unavailable');
      }
      await navigator.clipboard.writeText(outputText);
      setCopied(true);
      const tokCount = compileResult?.stats?.compiled_tokens ?? estimateTokensQuick(outputText);
      pushToast({
        tone: 'ok',
        title: '已复制编译结果',
        description: `${countCodePoints(outputText)} 字 · ${tokCount} tok`,
      });
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 1500);
    } catch {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
      setCopied(false);
      pushToast({
        tone: 'error',
        title: '复制失败',
        description: '当前环境不支持剪贴板写入，请手动选中文本复制。',
      });
    }
  };

  const origTok = compileResult?.stats?.original_tokens ?? null;
  const compTok = compileResult?.stats?.compiled_tokens ?? null;
  const deltaTok = origTok !== null && compTok !== null ? origTok - compTok : null;
  const savedPct =
    origTok !== null && compTok !== null && origTok > 0 ? ((1 - compTok / origTok) * 100).toFixed(1) : null;

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">
            <DecryptedText text="提示词编译台" animateOn="view" sequential speed={25} />
          </h1>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            零 LLM 潜力预分析、SSE 流式巴别语编译与结构/语义等价门禁
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <select
            aria-label="示例模板"
            value={selectedPreset}
            onChange={(e) => setSelectedPreset(e.target.value as keyof typeof DEMO_PROMPTS)}
            className="h-7 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-2 text-xs text-[var(--text-primary)]"
          >
            {Object.entries(DEMO_PROMPTS).map(([key, preset]) => (
              <option key={key} value={key}>
                {preset.label}
              </option>
            ))}
          </select>
          <Button
            size="sm"
            variant="secondary"
            onClick={() => handleInputChange(DEMO_PROMPTS[selectedPreset].text)}
          >
            填入示例
          </Button>
          <Button
            size="sm"
            variant={showOperators ? 'primary' : 'ghost'}
            aria-pressed={showOperators}
            onClick={() => setShowOperators((prev) => !prev)}
          >
            公共符号
          </Button>
          <Button
            size="sm"
            variant={showHistory ? 'primary' : 'ghost'}
            aria-pressed={showHistory}
            onClick={() => setShowHistory((prev) => !prev)}
          >
            <History className="h-3.5 w-3.5" aria-hidden="true" />
            <span>历史 ({historyRecords.length})</span>
          </Button>
        </div>
      </div>

      {showOperators && (
        <div className="flex flex-wrap items-center gap-1.5 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3 py-2">
          <span className="mr-1 font-mono text-xs text-[var(--text-muted)]">插入算子</span>
          {LOGIC_OPERATORS.map((op) => (
            <button
              key={op.sym}
              type="button"
              onClick={() => handleInsertOperator(op.sym)}
              className="inline-flex items-center gap-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 py-0.5 text-xs text-[var(--text-secondary)] hover:border-[var(--accent-primary)] hover:text-[var(--text-primary)]"
            >
              <code className="text-[var(--accent-cyan)]">{op.sym}</code>
              <span>{op.name}</span>
            </button>
          ))}
        </div>
      )}

      {showHistory && (
        <CompileHistoryDrawer
          records={historyRecords}
          onSelect={(rec) => {
            if (compiling) abortActiveCompile(false);
            setRawInput(rec.text);
            draftBufferRef.current = rec.compiled;
            setOutputText(rec.compiled);
            setShowHistory(false);
          }}
          onClear={() => {
            writeLocalCompileHistory([]);
            setHistoryRecords([]);
            pushToast({ tone: 'info', title: '已清空本地编译历史' });
          }}
        />
      )}

      <div className="babel-hairline-panel space-y-3 p-3">
        <DomainPackSelector
          packs={domainPacks}
          selectedDomains={selectedDomains}
          loading={domainsLoading}
          warning={domainWarning}
          error={domainError}
          onToggleDomain={handleToggleDomain}
          onRefresh={() => void loadDomains()}
        />

        <div className="border-t border-[var(--border-subtle)] pt-2">
          <button
            type="button"
            onClick={() => setShowAdvanced((prev) => !prev)}
            aria-expanded={showAdvanced}
            className="inline-flex items-center gap-1.5 text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
          >
            <SlidersHorizontal className="h-3.5 w-3.5" aria-hidden="true" />
            <span>计数编码与盲读阅读器设置（默认继承方案 {profileName || 'default'}）</span>
          </button>

          {showAdvanced && (
            <div className="mt-2.5 grid grid-cols-1 gap-3 sm:grid-cols-3">
              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">目标 Token 编码</span>
                <select
                  aria-label="目标 Token 编码"
                  value={tokenEncoding}
                  onChange={(e) => {
                    if (compiling) abortActiveCompile(false, 'Token 编码已切换，已中止当前编译。');
                    setTokenEncoding(e.target.value);
                  }}
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
                >
                  <option value="">继承方案</option>
                  <option value="estimate">estimate · 启发式估算</option>
                  <option value="cl100k_base">cl100k_base · 精确文本计数</option>
                  <option value="o200k_base">o200k_base · 精确文本计数</option>
                </select>
              </label>

              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">校验模式</span>
                <select
                  aria-label="校验模式"
                  value={validationMode}
                  onChange={(e) => {
                    if (compiling) abortActiveCompile(false, '校验模式已切换，已中止当前编译。');
                    setValidationMode(e.target.value as '' | ValidationMode);
                  }}
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 text-xs text-[var(--text-primary)]"
                >
                  <option value="">继承方案</option>
                  <option value="compare">compare · 原文对照</option>
                  <option value="blind">blind · 独立盲读对照</option>
                </select>
              </label>

              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">盲读阅读器覆盖</span>
                <input
                  type="text"
                  aria-label="盲读阅读器覆盖"
                  value={readerProfile}
                  disabled={validationMode !== 'blind'}
                  onChange={(e) => {
                    if (compiling) abortActiveCompile(false, '阅读器设置已更改，已中止当前编译。');
                    setReaderProfile(e.target.value);
                  }}
                  placeholder={validationMode === 'blind' ? '留空与编译方案相同' : '仅 blind 模式生效'}
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)] disabled:opacity-50"
                />
              </label>
            </div>
          )}
        </div>
      </div>

      {/* Dual-pane IDE workbench */}
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {/* Left pane: 原文 Prompt */}
        <section className="babel-hairline-panel flex flex-col overflow-hidden" aria-label="原文 Prompt 工作区">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
            <div className="flex items-center gap-2">
              <Terminal className="h-3.5 w-3.5 text-[var(--accent-cyan)]" aria-hidden="true" />
              <label htmlFor="compiler-raw-input" className="text-xs font-semibold text-[var(--text-primary)]">
                原文 Prompt
              </label>
              <span
                data-testid="codepoint-counter"
                className="font-mono text-xs text-[var(--text-muted)] tabular-nums"
              >
                {codePointCount} 字 · ~{estimatedInputTokens} tok
              </span>
            </div>
            <div className="flex items-center gap-1.5">
              <Button size="sm" variant="ghost" onClick={() => void runAnalyze(rawInput)} disabled={!rawInput.trim() || analyzing}>
                潜力诊断
              </Button>
              <Button size="sm" variant="ghost" onClick={handleClearInput} disabled={!rawInput && !outputText}>
                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                <span>清空</span>
              </Button>
            </div>
          </div>

          <div className="space-y-2.5 p-3 flex-1 flex flex-col">
            <CompileInsightBar
              analysis={analysis}
              analyzing={analyzing}
              analyzeError={analyzeError}
              routePreview={routePreview}
              selectedDomains={selectedDomains}
              onApplyDomain={handleApplySuggestedDomain}
            />

            <textarea
              id="compiler-raw-input"
              ref={textareaRef}
              value={rawInput}
              onChange={(e) => handleInputChange(e.target.value)}
              onKeyDown={(e) => {
                if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
                  e.preventDefault();
                  void handleRunCompile(false);
                }
              }}
              rows={15}
              placeholder="在此输入或粘贴提示词、工作流规范、SOP 或 JSON Schema……（按 ⌘+Enter / Ctrl+Enter 立即编译）"
              className="w-full flex-1 min-h-[300px] resize-y rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
            />
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
            <div className="flex flex-wrap items-center gap-3">
              <label className="flex items-center gap-1.5 text-xs text-[var(--text-secondary)]">
                <span>策略</span>
                <select
                  aria-label="编译策略"
                  value={strategy}
                  onChange={(e) => handleStrategyChange(e.target.value as CompilerStrategyOption)}
                  className="h-7 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
                >
                  <option value="auto">auto · 自动策略</option>
                  <option value="local">local · 本地无损</option>
                  <option value="local_fast">local_fast · 极速本地 (&lt;1ms)</option>
                  <option value="deep">deep · 深度语义 (LLM)</option>
                </select>
              </label>

              <label className="inline-flex items-center gap-1.5 text-xs text-[var(--text-secondary)]">
                <input
                  type="checkbox"
                  checked={verify}
                  onChange={(e) => handleVerifyChange(e.target.checked)}
                  className="h-3.5 w-3.5 accent-[var(--accent-primary)]"
                />
                <span>严格校验</span>
              </label>
            </div>

            <div className="flex items-center gap-2">
              <span className="hidden sm:inline font-mono text-xs text-[var(--text-faint)]">⌘/Ctrl+↵</span>
              {compiling && (
                <Button size="sm" variant="danger" onClick={handleStopCompile}>
                  <Square className="h-3 w-3" aria-hidden="true" />
                  <span>停止 ({elapsedSeconds.toFixed(1)}s)</span>
                </Button>
              )}
              <Button
                size="sm"
                variant="secondary"
                disabled={!rawInput.trim() || compiling}
                onClick={() => void handleRunCompile(true)}
              >
                <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
                <span>重编译</span>
              </Button>
              <Button
                size="sm"
                variant="primary"
                disabled={!rawInput.trim() || compiling}
                loading={compiling}
                onClick={() => void handleRunCompile(false)}
              >
                <Play className="h-3.5 w-3.5" aria-hidden="true" />
                <span>{compiling ? '编译中…' : '编译'}</span>
              </Button>
            </div>
          </div>
        </section>

        {/* Right pane: Babel 语义图输出 */}
        <section className="babel-hairline-panel flex flex-col overflow-hidden" aria-label="Babel 语义图输出工作区">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
            <div className="flex flex-wrap items-center gap-2">
              <Sparkles className="h-3.5 w-3.5 text-[var(--accent-primary)]" aria-hidden="true" />
              <label htmlFor="compiler-output-area" className="text-xs font-semibold text-[var(--text-primary)]">
                Babel 语义图输出
              </label>
              {completionRevealSeq > 0 && !compiling && outputText && (
                <span className="font-mono text-xs text-[var(--status-ok)]">
                  <DecryptedText
                    key={completionRevealSeq}
                    text="· 已收敛"
                    animateOn="view"
                    sequential
                    speed={22}
                  />
                </span>
              )}
              {compileResult?.cache_hit && <StatusTag tone="info" label="CACHE HIT" />}
              {compileResult?.strategy && (
                <StatusTag
                  tone="neutral"
                  label={RESULT_STRATEGY_LABELS[compileResult.strategy] || compileResult.strategy}
                />
              )}
            </div>

            <div className="flex items-center gap-1.5">
              <Button
                size="sm"
                variant={showDiff ? 'primary' : 'ghost'}
                disabled={!outputText}
                aria-pressed={showDiff}
                onClick={() => setShowDiff((prev) => !prev)}
              >
                <GitCompare className="h-3.5 w-3.5" aria-hidden="true" />
                <span>{showDiff ? '返回文本' : 'Diff 对比'}</span>
              </Button>
              <Button size="sm" variant="secondary" disabled={!outputText} onClick={() => void handleCopyOutput()}>
                {copied ? <Check className="h-3.5 w-3.5 text-[var(--status-ok)]" aria-hidden="true" /> : <ClipboardCopy className="h-3.5 w-3.5" aria-hidden="true" />}
                <span>{copied ? '已复制' : '复制'}</span>
              </Button>
            </div>
          </div>

          <div className="flex-1 space-y-3 p-3 flex flex-col">
            {/* Live stage progress bar */}
            <AnimatePresence initial={false}>
              {compiling && (
                <motion.div
                  initial={{ opacity: 0, y: -4 }}
                  animate={{ opacity: 1, y: 0 }}
                  exit={{ opacity: 0, y: -4 }}
                  transition={{ duration: 0.16 }}
                  role="status"
                  aria-live="polite"
                  className="flex items-center justify-between gap-3 border-t border-b border-[var(--accent-primary)]/40 bg-[var(--accent-tint)] px-3 py-2 text-xs"
                >
                  <div className="flex items-center gap-2">
                    <span className="h-2 w-2 animate-pulse rounded-[1px] bg-[var(--accent-cyan)]" aria-hidden="true" />
                    <span className="font-medium text-[var(--text-primary)]">{stageLabel || '编译中…'}</span>
                  </div>
                  <span className="font-mono text-xs text-[var(--text-secondary)] tabular-nums">
                    {elapsedSeconds.toFixed(1)}s
                  </span>
                </motion.div>
              )}
            </AnimatePresence>

            {/* Telemetry strip on result */}
            {compileResult && origTok !== null && compTok !== null && (
              <div className="grid grid-cols-2 gap-3 border-t border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-2 font-mono text-xs tabular-nums sm:grid-cols-4">
                <div>
                  <div className="text-xs text-[var(--text-muted)]">Token 压缩</div>
                  <div className="mt-0.5 text-[var(--text-primary)]">
                    <CountUp to={origTok} duration={0.45} /> → <CountUp to={compTok} duration={0.45} />
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">Token 净变化</div>
                  <div
                    className={`mt-0.5 ${
                      deltaTok !== null && deltaTok > 0
                        ? 'text-[var(--status-ok)]'
                        : deltaTok !== null && deltaTok < 0
                          ? 'text-[var(--status-warn)]'
                          : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {deltaTok !== null
                      ? deltaTok > 0
                        ? `-${deltaTok} tok`
                        : deltaTok < 0
                          ? `+${Math.abs(deltaTok)} tok`
                          : '0 tok'
                      : '—'}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">缩减比例</div>
                  <div className="mt-0.5 text-[var(--status-ok)]">
                    {savedPct !== null ? `${savedPct}%` : compileResult.stats.compression_ratio || '—'}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">耗时 · 编码</div>
                  <div className="mt-0.5 text-[var(--text-secondary)]">
                    {compileResult.elapsed_ms} ms · {compileResult.stats.measurement_encoding || 'estimate'}
                  </div>
                </div>
              </div>
            )}

            {showDiff && outputText ? (
              <DiffViewer
                original={rawInput}
                compiled={outputText}
                originalLabel="原文 Prompt"
                compiledLabel="Babel 语义图输出"
                className="!border-0 !rounded-none !bg-[var(--bg-inset)]"
              />
            ) : (
              <textarea
                id="compiler-output-area"
                readOnly
                value={outputText}
                rows={15}
                placeholder="编译后的紧凑巴别语语义图将流式输出在此处……"
                className="w-full flex-1 min-h-[300px] resize-y rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
              />
            )}

            <ValidationBreakdown
              validation={validation}
              detailMessage={validationDetail}
              showSettingsAction={missingKeyFlag}
              onOpenSettings={() => dispatchOpenSettingsEvent(onOpenSettings)}
            />
          </div>
        </section>
      </div>
    </section>
  );
}
