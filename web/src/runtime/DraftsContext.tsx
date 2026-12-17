import React, { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react';
import { apiClient, BabelApiError } from '../api/client';
import type {
  CompileResp,
  CompileStrategy,
  PromptAnalysis,
  ValidationMode,
  ValidationResult,
} from '../api/types';
import type { CompileHistoryRecord } from '../components/compiler/CompilePresetsBar';

export type CompilerStrategyOption = CompileStrategy | 'local_fast';

export interface CompilerDraftState {
  rawInput: string;
  outputText: string;
  strategy: CompilerStrategyOption;
  verify: boolean;
  tokenEncoding: string;
  validationMode: '' | ValidationMode;
  readerProfile: string;
  selectedDomains: string[];
  analysis: PromptAnalysis | null;
  analyzedText: string;
  analyzing: boolean;
  analyzeError: string;
  compiling: boolean;
  stageLabel: string;
  compileStartedAt: number | null;
  compileResult: CompileResp | null;
  validation: ValidationResult | null;
  validationDetail: string;
  missingKeyFlag: boolean;
  showOperators: boolean;
  showAdvanced: boolean;
  showDiff: boolean;
  showHistory: boolean;
  selectedPreset: string;
  sessionHistory: CompileHistoryRecord[];
}

export interface SettingsDraftMemory {
  selectedProfile: string;
  dirty: boolean;
  draft: Record<string, unknown> | null;
}

export interface RunCompileParams {
  profileName?: string;
  noCache?: boolean;
  onOpenSettings?: () => void;
}

export interface DraftsContextValue {
  compiler: CompilerDraftState;
  updateCompiler: (patch: Partial<CompilerDraftState>) => void;
  setCompilerInput: (nextText: string) => void;
  runCompilerAnalyze: (text: string, profileName?: string, tokenEncodingOverride?: string) => Promise<void>;
  runCompilerStream: (params: RunCompileParams) => Promise<void>;
  abortCompilerStream: (clearOutput?: boolean, notice?: string) => void;
  clearCompilerWorkspace: () => void;
  clearCompilerSessionHistory: () => void;
  selectCompilerHistoryRecord: (rec: CompileHistoryRecord) => void;
  // Settings draft & unsaved guard
  settingsDirty: boolean;
  setSettingsDirty: (dirty: boolean) => void;
  settingsDraft: SettingsDraftMemory | null;
  setSettingsDraft: (next: SettingsDraftMemory | null) => void;
  // Domains unsaved flag
  domainsDirty: boolean;
  setDomainsDirty: (dirty: boolean) => void;
}

const COMPILE_HISTORY_LIMIT = 15;

const STAGE_LABELS: Record<string, string> = {
  analyzing: '结构与潜力分析中',
  generating: '流式生成巴别语',
  compiling: '语义图编译中',
  rewriting: '结构规范重写中',
  validating: '语义等价校验中',
};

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

export function createInitialCompilerDraft(): CompilerDraftState {
  return {
    rawInput: '',
    outputText: '',
    strategy: 'auto',
    verify: true,
    tokenEncoding: '',
    validationMode: '',
    readerProfile: '',
    selectedDomains: [],
    analysis: null,
    analyzedText: '',
    analyzing: false,
    analyzeError: '',
    compiling: false,
    stageLabel: '',
    compileStartedAt: null,
    compileResult: null,
    validation: null,
    validationDetail: '',
    missingKeyFlag: false,
    showOperators: false,
    showAdvanced: false,
    showDiff: false,
    showHistory: false,
    selectedPreset: 'sop',
    sessionHistory: [],
  };
}

export interface NavigationDirtyValue {
  settingsDirty: boolean;
  domainsDirty: boolean;
}

export interface ShellDraftStatusValue {
  settingsDirty: boolean;
  compileStartedAt: number | null;
}

const DraftsContext = createContext<DraftsContextValue | null>(null);
const NavigationDirtyContext = createContext<NavigationDirtyValue | null>(null);
const ShellDraftStatusContext = createContext<ShellDraftStatusValue | null>(null);

export function DraftsProvider({ children }: { children: React.ReactNode }) {
  const [compiler, setCompiler] = useState<CompilerDraftState>(createInitialCompilerDraft);
  const [settingsDirty, setSettingsDirty] = useState(false);
  const [settingsDraft, setSettingsDraft] = useState<SettingsDraftMemory | null>(null);
  const [domainsDirty, setDomainsDirty] = useState(false);

  const compilerRef = useRef(compiler);
  compilerRef.current = compiler;

  const compileSeqRef = useRef(0);
  const compileAbortRef = useRef<AbortController | null>(null);
  const analyzeSeqRef = useRef(0);
  const analyzeAbortRef = useRef<AbortController | null>(null);
  const draftBufferRef = useRef('');
  const rafIdRef = useRef<number | null>(null);

  const cancelPendingRaf = useCallback(() => {
    if (rafIdRef.current !== null && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(rafIdRef.current);
    }
    rafIdRef.current = null;
  }, []);

  const flushDraftToOutput = useCallback(() => {
    cancelPendingRaf();
    const text = draftBufferRef.current;
    setCompiler((prev) => ({ ...prev, outputText: text }));
  }, [cancelPendingRaf]);

  const scheduleDraftFlush = useCallback(() => {
    if (typeof requestAnimationFrame !== 'function') {
      const text = draftBufferRef.current;
      setCompiler((prev) => ({ ...prev, outputText: text }));
      return;
    }
    if (rafIdRef.current !== null) return;
    rafIdRef.current = requestAnimationFrame(() => {
      rafIdRef.current = null;
      const text = draftBufferRef.current;
      setCompiler((prev) => ({ ...prev, outputText: text }));
    });
  }, []);

  useEffect(() => {
    return () => {
      compileSeqRef.current += 1;
      compileAbortRef.current?.abort();
      analyzeSeqRef.current += 1;
      analyzeAbortRef.current?.abort();
      cancelPendingRaf();
    };
  }, [cancelPendingRaf]);

  const updateCompiler = useCallback((patch: Partial<CompilerDraftState>) => {
    setCompiler((prev) => ({ ...prev, ...patch }));
  }, []);

  const abortCompilerStream = useCallback(
    (clearOutput = false, notice = '') => {
      const wasActive = compilerRef.current.compiling || compileAbortRef.current !== null;
      compileSeqRef.current += 1;
      if (compileAbortRef.current) {
        compileAbortRef.current.abort();
        compileAbortRef.current = null;
      }
      cancelPendingRaf();

      if (clearOutput) {
        draftBufferRef.current = '';
      }

      setCompiler((prev) => ({
        ...prev,
        compiling: false,
        stageLabel: '',
        compileStartedAt: null,
        ...(clearOutput
          ? {
              outputText: '',
              compileResult: null,
              showDiff: false,
            }
          : {}),
        ...(wasActive || notice
          ? {
              validation: notice
                ? {
                    status: 'not_run',
                    method: 'none',
                    policy_version: 'semantic-gate-v2',
                    issues: [notice],
                  }
                : null,
              validationDetail: '',
              missingKeyFlag: false,
            }
          : {}),
      }));
    },
    [cancelPendingRaf],
  );

  const setCompilerInput = useCallback(
    (nextText: string) => {
      if (compilerRef.current.compiling) {
        abortCompilerStream(false, '输入已更改，已自动中止当前编译，请重新编译。');
        setCompiler((prev) => ({ ...prev, rawInput: nextText }));
        return;
      }
      setCompiler((prev) => ({
        ...prev,
        rawInput: nextText,
        ...(prev.compileResult || prev.validation || prev.validationDetail
          ? {
              validation: prev.compileResult
                ? {
                    status: 'not_run',
                    method: 'none',
                    policy_version: 'semantic-gate-v2',
                    issues: ['原文已更改，当前结果可能已过期，请重新编译。'],
                  }
                : null,
              validationDetail: '',
              missingKeyFlag: false,
            }
          : {}),
      }));
    },
    [abortCompilerStream],
  );

  const runCompilerAnalyze = useCallback(
    async (text: string, profileName?: string, tokenEncodingOverride?: string) => {
      const trimmed = text.trim();
      const seq = ++analyzeSeqRef.current;
      analyzeAbortRef.current?.abort();
      if (!trimmed) {
        analyzeAbortRef.current = null;
        setCompiler((prev) => ({
          ...prev,
          analysis: null,
          analyzedText: '',
          analyzing: false,
          analyzeError: '',
        }));
        return;
      }

      const controller = new AbortController();
      analyzeAbortRef.current = controller;
      setCompiler((prev) => ({ ...prev, analyzing: true, analyzeError: '' }));

      const enc = tokenEncodingOverride ?? compilerRef.current.tokenEncoding;
      try {
        const res = await apiClient.analyze(
          {
            text,
            ...(enc ? { token_encoding: enc } : {}),
            ...(profileName ? { profile: profileName } : {}),
          },
          controller.signal,
        );
        if (seq !== analyzeSeqRef.current) return;
        setCompiler((prev) => ({ ...prev, analysis: res, analyzedText: text }));
      } catch (err) {
        if (seq !== analyzeSeqRef.current) return;
        if (err instanceof DOMException && err.name === 'AbortError') return;
        if (err instanceof Error && err.name === 'AbortError') return;
        setCompiler((prev) => ({
          ...prev,
          analyzeError: err instanceof Error ? err.message : '潜力分析失败',
        }));
      } finally {
        if (seq === analyzeSeqRef.current) {
          setCompiler((prev) => ({ ...prev, analyzing: false }));
        }
      }
    },
    [],
  );

  const runCompilerStream = useCallback(
    async ({ profileName = '', noCache = false, onOpenSettings }: RunCompileParams) => {
      const current = compilerRef.current;
      const inputText = current.rawInput;
      if (!inputText.trim()) return;

      const seq = ++compileSeqRef.current;
      compileAbortRef.current?.abort();
      const controller = new AbortController();
      compileAbortRef.current = controller;

      cancelPendingRaf();
      draftBufferRef.current = '';
      const startedAt = Date.now();

      setCompiler((prev) => ({
        ...prev,
        outputText: '',
        compileResult: null,
        validation: null,
        validationDetail: '',
        missingKeyFlag: false,
        showDiff: false,
        compileStartedAt: startedAt,
        stageLabel: '准备编译上下文',
        compiling: true,
      }));

      const effectiveValidationMode = current.validationMode || undefined;
      const effectiveReader =
        effectiveValidationMode === 'blind' && current.readerProfile ? current.readerProfile : undefined;

      try {
        const resp = await apiClient.compileStream(
          {
            text: inputText,
            ...(profileName ? { profile: profileName } : {}),
            domains: current.selectedDomains,
            strategy: current.strategy,
            parallel_chunks: current.strategy !== 'local' && current.strategy !== 'local_fast',
            ...(current.tokenEncoding ? { token_encoding: current.tokenEncoding } : {}),
            ...(effectiveValidationMode ? { validation_mode: effectiveValidationMode } : {}),
            ...(effectiveReader !== undefined ? { reader_profile: effectiveReader } : {}),
            verify: current.verify,
            strict_gate: current.verify,
            no_cache: noCache,
          },
          {
            onStage: (stage, meta) => {
              if (seq !== compileSeqRef.current) return;
              const label =
                stage === 'generating' && meta.chunk_total && meta.chunk_total > 1
                  ? `并行编译中 (${meta.chunk_done ?? 0}/${meta.chunk_total} 块)`
                  : STAGE_LABELS[stage] || stage || '处理中';
              setCompiler((prev) => ({ ...prev, stageLabel: label }));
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

        setCompiler((prev) => {
          let nextHistory = prev.sessionHistory;
          if (finalCompiled.trim() && resp.validation?.status !== 'failed' && resp.validation?.status !== 'error') {
            const now = new Date();
            const ts = `${String(now.getHours()).padStart(2, '0')}:${String(now.getMinutes()).padStart(2, '0')}`;
            const nextRecord: CompileHistoryRecord = {
              ts,
              strategy: resp.strategy || current.strategy,
              text: inputText,
              compiled: finalCompiled,
              origTok: resp.stats?.original_tokens,
              compTok: resp.stats?.compiled_tokens,
              elapsedMs: resp.elapsed_ms,
              validationStatus: resp.validation?.status,
            };
            const deduped = prev.sessionHistory.filter(
              (item) =>
                !(
                  item.text === nextRecord.text &&
                  item.compiled === nextRecord.compiled &&
                  item.strategy === nextRecord.strategy
                ),
            );
            nextHistory = [nextRecord, ...deduped].slice(0, COMPILE_HISTORY_LIMIT);
          }

          return {
            ...prev,
            outputText: finalCompiled,
            compileResult: resp,
            validation: resp.validation,
            validationDetail: resp.reason || '',
            sessionHistory: nextHistory,
          };
        });
      } catch (err) {
        if (seq !== compileSeqRef.current) return;
        if (err instanceof DOMException && err.name === 'AbortError') return;
        if (err instanceof Error && err.name === 'AbortError') return;

        cancelPendingRaf();
        const apiErr = err instanceof BabelApiError ? err : null;
        const errData = apiErr?.data as Partial<CompileResp> | undefined;

        if (errData?.compiled) {
          draftBufferRef.current = errData.compiled;
        }

        const fallbackValidation: ValidationResult = apiErr?.validation ?? {
          status: apiErr?.status === 422 ? 'failed' : 'error',
          method: 'none',
          policy_version: 'semantic-gate-v2',
          issues: [],
        };
        const missingKey = isMissingApiKeyError(err);

        setCompiler((prev) => ({
          ...prev,
          ...(errData?.compiled
            ? {
                outputText: errData.compiled,
                compileResult: errData as CompileResp,
              }
            : {}),
          validation: fallbackValidation,
          validationDetail: err instanceof Error ? err.message : '编译请求失败',
          missingKeyFlag: missingKey,
        }));

        if (missingKey) {
          if (typeof window !== 'undefined') {
            window.dispatchEvent(new CustomEvent('babel:open-settings'));
          }
          onOpenSettings?.();
        }
      } finally {
        if (seq === compileSeqRef.current) {
          compileAbortRef.current = null;
          setCompiler((prev) => ({
            ...prev,
            compiling: false,
            stageLabel: '',
            compileStartedAt: null,
          }));
        }
      }
    },
    [cancelPendingRaf, flushDraftToOutput, scheduleDraftFlush],
  );

  const clearCompilerWorkspace = useCallback(() => {
    compileSeqRef.current += 1;
    compileAbortRef.current?.abort();
    compileAbortRef.current = null;
    analyzeSeqRef.current += 1;
    analyzeAbortRef.current?.abort();
    analyzeAbortRef.current = null;
    cancelPendingRaf();
    draftBufferRef.current = '';

    setCompiler((prev) => ({
      ...createInitialCompilerDraft(),
      sessionHistory: prev.sessionHistory,
      selectedPreset: prev.selectedPreset,
    }));
  }, [cancelPendingRaf]);

  const clearCompilerSessionHistory = useCallback(() => {
    setCompiler((prev) => ({ ...prev, sessionHistory: [] }));
  }, []);

  const selectCompilerHistoryRecord = useCallback(
    (rec: CompileHistoryRecord) => {
      if (compilerRef.current.compiling) {
        abortCompilerStream(false);
      }
      draftBufferRef.current = rec.compiled;
      setCompiler((prev) => ({
        ...prev,
        rawInput: rec.text,
        outputText: rec.compiled,
        showHistory: false,
      }));
    },
    [abortCompilerStream],
  );

  const value = useMemo<DraftsContextValue>(
    () => ({
      compiler,
      updateCompiler,
      setCompilerInput,
      runCompilerAnalyze,
      runCompilerStream,
      abortCompilerStream,
      clearCompilerWorkspace,
      clearCompilerSessionHistory,
      selectCompilerHistoryRecord,
      settingsDirty,
      setSettingsDirty,
      settingsDraft,
      setSettingsDraft,
      domainsDirty,
      setDomainsDirty,
    }),
    [
      abortCompilerStream,
      clearCompilerSessionHistory,
      clearCompilerWorkspace,
      compiler,
      domainsDirty,
      runCompilerAnalyze,
      runCompilerStream,
      selectCompilerHistoryRecord,
      setCompilerInput,
      settingsDirty,
      settingsDraft,
      updateCompiler,
    ],
  );

  const navigationDirty = useMemo<NavigationDirtyValue>(
    () => ({ settingsDirty, domainsDirty }),
    [domainsDirty, settingsDirty],
  );

  const shellDraftStatus = useMemo<ShellDraftStatusValue>(
    () => ({
      settingsDirty,
      compileStartedAt: compiler.compiling ? compiler.compileStartedAt : null,
    }),
    [compiler.compileStartedAt, compiler.compiling, settingsDirty],
  );

  return (
    <NavigationDirtyContext.Provider value={navigationDirty}>
      <ShellDraftStatusContext.Provider value={shellDraftStatus}>
        <DraftsContext.Provider value={value}>{children}</DraftsContext.Provider>
      </ShellDraftStatusContext.Provider>
    </NavigationDirtyContext.Provider>
  );
}

export function useDrafts(): DraftsContextValue {
  const ctx = useContext(DraftsContext);
  if (!ctx) {
    throw new Error('useDrafts must be used within DraftsProvider');
  }
  return ctx;
}

export function useOptionalDrafts(): DraftsContextValue | null {
  return useContext(DraftsContext);
}

export function useNavigationDirty(): NavigationDirtyValue {
  const ctx = useContext(NavigationDirtyContext);
  if (!ctx) {
    throw new Error('useNavigationDirty must be used within DraftsProvider');
  }
  return ctx;
}

export function useOptionalShellDraftStatus(): ShellDraftStatusValue | null {
  return useContext(ShellDraftStatusContext);
}

/**
 * Leaf-level live elapsed seconds timer driven by compileStartedAt timestamp.
 * Keeps 10Hz/1Hz timer ticks isolated to leaf UI nodes instead of re-rendering DraftsProvider consumers.
 */
export function useCompileElapsedSeconds(startedAt: number | null, intervalMs = 100): number {
  const [elapsed, setElapsed] = useState(() =>
    startedAt !== null ? Math.max(0, (Date.now() - startedAt) / 1000) : 0,
  );

  useEffect(() => {
    if (startedAt === null) {
      setElapsed(0);
      return undefined;
    }
    const sync = () => setElapsed(Math.max(0, (Date.now() - startedAt) / 1000));
    sync();
    const timer = window.setInterval(sync, intervalMs);
    return () => window.clearInterval(timer);
  }, [intervalMs, startedAt]);

  return elapsed;
}

export function CompileElapsedText({
  startedAt,
  decimals = 1,
  intervalMs = 100,
}: {
  startedAt: number | null;
  decimals?: number;
  intervalMs?: number;
}) {
  const elapsed = useCompileElapsedSeconds(startedAt, intervalMs);
  return <>{elapsed.toFixed(decimals)}s</>;
}
