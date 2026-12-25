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
import { apiClient, countCodePoints } from '../../api/client';
import type { DomainsResponse, ValidationMode } from '../../api/types';
import ABComparePanel from '../../components/compiler/ABComparePanel';
import CompileInsightBar, {
  estimateTokensQuick,
  predictCompileRoute,
} from '../../components/compiler/CompileInsightBar';
import {
  CompileHistoryDrawer,
  DEMO_PROMPTS,
  LOGIC_OPERATORS,
} from '../../components/compiler/CompilePresetsBar';
import DomainPackSelector from '../../components/compiler/DomainPackSelector';
import ValidationBreakdown from '../../components/compiler/ValidationBreakdown';
import Button from '../../components/ui/Button';
import DiffViewer from '../../components/ui/DiffViewer';
import StatusTag from '../../components/ui/StatusTag';
import { useToast } from '../../components/ui/ToastProvider';
import {
  CompileElapsedText,
  DraftsProvider,
  useDrafts,
  useOptionalDrafts,
  type CompilerStrategyOption,
} from '../../runtime/DraftsContext';
import { useRuntime } from '../../runtime/RuntimeContext';
import { useServerQuery } from '../../runtime/useServerQuery';
import type { ViewProps } from '../proxy/ProxyPage';
import PolicyComparePanel from './PolicyComparePanel';

export type { CompilerStrategyOption };
export type CompilerWorkbenchMode = 'single' | 'compare' | 'ab-eval';

export const COMPILER_OPEN_COMPARE_STORAGE_KEY = 'babel:compiler_open_compare';

export interface CompilerViewProps extends ViewProps {
  onOpenSettings?: () => void;
}

const RESULT_STRATEGY_LABELS: Record<string, string> = {
  local_fast: '本地无损 (<1ms)',
  passthrough: '短文本直通 (<1ms)',
  llm_parallel: '分段并行编译',
  llm_compile: '语义编译',
};

function dispatchOpenSettingsEvent(onOpenSettings?: () => void): void {
  if (typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent('babel:open-settings'));
  }
  onOpenSettings?.();
}

function CompilerWorkspaceInner({ health: propHealth, authRevision, onOpenSettings }: CompilerViewProps) {
  const { pushToast } = useToast();
  const runtime = useRuntime();
  const drafts = useDrafts();
  const { compiler } = drafts;

  const health = runtime.health ?? propHealth;
  const isOffline = runtime.isOffline;
  const profileName = health?.profile?.name || '';

  const [copied, setCopied] = useState(false);
  const [workbenchMode, setWorkbenchMode] = useState<CompilerWorkbenchMode>('single');
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const copyTimerRef = useRef<number | null>(null);

  // Inspector handoff contract: automatically enter compare mode when launched from RequestInspectorDrawer.
  useEffect(() => {
    try {
      if (
        typeof sessionStorage !== 'undefined' &&
        sessionStorage.getItem(COMPILER_OPEN_COMPARE_STORAGE_KEY) === '1'
      ) {
        sessionStorage.removeItem(COMPILER_OPEN_COMPARE_STORAGE_KEY);
        setWorkbenchMode('compare');
      }
    } catch {
      // Ignore restricted sessionStorage access.
    }
  }, [compiler.rawInput]);

  const domainsQuery = useServerQuery<DomainsResponse>({
    queryFn: (signal) => apiClient.getDomains(signal),
    deps: [authRevision],
  });

  const domainPacks = useMemo(
    () => (Array.isArray(domainsQuery.data?.domains) ? domainsQuery.data.domains : []),
    [domainsQuery.data?.domains],
  );
  const domainWarning = domainsQuery.data?.warning ? String(domainsQuery.data.warning) : '';
  const domainError = domainsQuery.error || '';

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  // Debounced prompt analysis (in-memory only, never persisted to localStorage)
  const { rawInput, tokenEncoding } = compiler;
  const { runCompilerAnalyze } = drafts;
  useEffect(() => {
    if (!rawInput.trim()) {
      void runCompilerAnalyze('', profileName, tokenEncoding);
      return undefined;
    }
    if (isOffline) return undefined;
    const timer = window.setTimeout(() => {
      void runCompilerAnalyze(rawInput, profileName, tokenEncoding);
    }, 280);
    return () => window.clearTimeout(timer);
  }, [isOffline, profileName, rawInput, runCompilerAnalyze, tokenEncoding]);

  const codePointCount = useMemo(() => countCodePoints(compiler.rawInput), [compiler.rawInput]);
  const estimatedInputTokens = useMemo(
    () => (compiler.rawInput.trim() ? estimateTokensQuick(compiler.rawInput) : 0),
    [compiler.rawInput],
  );
  const routePreview = useMemo(
    () => predictCompileRoute(compiler.rawInput, compiler.strategy),
    [compiler.rawInput, compiler.strategy],
  );

  const handleStrategyChange = (nextStrategy: CompilerStrategyOption) => {
    if (compiler.compiling) {
      drafts.abortCompilerStream(false, '编译策略已切换，已自动中止当前编译。');
    }
    drafts.updateCompiler({ strategy: nextStrategy });
  };

  const handleVerifyChange = (nextVerify: boolean) => {
    if (compiler.compiling) {
      drafts.abortCompilerStream(false, '校验开关已切换，已自动中止当前编译。');
    }
    drafts.updateCompiler({ verify: nextVerify });
  };

  const handleToggleDomain = (name: string) => {
    if (name === 'common') return;
    if (compiler.compiling) {
      drafts.abortCompilerStream(false, '领域词包已修改，已自动中止当前编译。');
    }
    const exists = compiler.selectedDomains.includes(name);
    drafts.updateCompiler({
      selectedDomains: exists
        ? compiler.selectedDomains.filter((item) => item !== name)
        : [...compiler.selectedDomains, name],
    });
  };

  const handleApplySuggestedDomain = (name: string) => {
    if (!name || name === 'common') return;
    if (!domainPacks.some((pack) => pack.name === name)) return;
    if (compiler.compiling) {
      drafts.abortCompilerStream(false, '已应用推荐领域，已中止进行中的编译。');
    }
    if (!compiler.selectedDomains.includes(name)) {
      drafts.updateCompiler({ selectedDomains: [...compiler.selectedDomains, name] });
    }
  };

  const handleInsertOperator = (sym: string) => {
    const el = textareaRef.current;
    if (!el) {
      drafts.setCompilerInput(compiler.rawInput + sym);
      return;
    }
    const start = el.selectionStart ?? compiler.rawInput.length;
    const end = el.selectionEnd ?? compiler.rawInput.length;
    const updated = compiler.rawInput.slice(0, start) + sym + compiler.rawInput.slice(end);
    drafts.setCompilerInput(updated);
    window.requestAnimationFrame?.(() => {
      el.focus();
      el.setSelectionRange(start + sym.length, start + sym.length);
    });
  };

  const handleRunCompile = useCallback(
    async (noCache = false) => {
      if (!compiler.rawInput.trim() || isOffline) return;
      setCopied(false);
      await drafts.runCompilerStream({ profileName, noCache, onOpenSettings });
    },
    [compiler.rawInput, drafts, isOffline, onOpenSettings, profileName],
  );

  const handleStopCompile = () => {
    drafts.abortCompilerStream(true, '已手动停止本次编译并清空暂存草稿。');
  };

  const handleClearWorkspace = () => {
    drafts.clearCompilerWorkspace();
    setCopied(false);
    pushToast({ tone: 'info', title: '已清空编译工作区' });
  };

  const handleCopyOutput = async () => {
    if (!compiler.outputText) return;
    try {
      if (!navigator.clipboard?.writeText) {
        throw new Error('clipboard_unavailable');
      }
      await navigator.clipboard.writeText(compiler.outputText);
      setCopied(true);
      const tokCount = compiler.compileResult?.stats?.compiled_tokens ?? estimateTokensQuick(compiler.outputText);
      pushToast({
        tone: 'ok',
        title: '已复制编译结果',
        description: `${countCodePoints(compiler.outputText)} 字 · ${tokCount} tok`,
      });
      if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopied(false);
      }, 1500);
    } catch {
      setCopied(false);
      pushToast({
        tone: 'error',
        title: '复制失败',
        description: '当前环境不支持剪贴板写入，请手动选中文本复制。',
      });
    }
  };

  const origTok = compiler.compileResult?.stats?.original_tokens ?? null;
  const compTok = compiler.compileResult?.stats?.compiled_tokens ?? null;
  const deltaTok = origTok !== null && compTok !== null ? origTok - compTok : null;
  const savedPct =
    origTok !== null && compTok !== null && origTok > 0 ? ((1 - compTok / origTok) * 100).toFixed(1) : null;
  const validationStatus = compiler.validation?.status;
  const isRejectedCompile = validationStatus === 'failed' || validationStatus === 'error';
  const presetKey = (
    compiler.selectedPreset in DEMO_PROMPTS ? compiler.selectedPreset : 'sop'
  ) as keyof typeof DEMO_PROMPTS;

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] pb-3">
        <div>
          <h1 className="m-0 text-xl font-semibold text-[var(--text-primary)]">提示词编译台</h1>
          <p className="m-0 mt-0.5 text-[13px] text-[var(--text-muted)]">
            零 LLM 潜力预分析、SSE 流式巴别语编译与等价门禁（草稿与编译进度保存在应用内存，切换页面不丢失）
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <div
            role="group"
            aria-label="编译工作模式"
            className="inline-flex flex-wrap items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
          >
            {(
              [
                { id: 'single', label: '单策略编译' },
                { id: 'compare', label: '双策略对比' },
                { id: 'ab-eval', label: '真实 A/B 保真对比' },
              ] as const
            ).map((opt) => {
              const active = workbenchMode === opt.id;
              return (
                <button
                  key={opt.id}
                  type="button"
                  aria-pressed={active}
                  onClick={() => setWorkbenchMode(opt.id)}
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

          <select
            aria-label="示例模板"
            value={presetKey}
            onChange={(e) => drafts.updateCompiler({ selectedPreset: e.target.value })}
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
            onClick={() => drafts.setCompilerInput(DEMO_PROMPTS[presetKey].text)}
          >
            填入示例
          </Button>
          <Button
            size="sm"
            variant={compiler.showOperators ? 'primary' : 'ghost'}
            aria-pressed={compiler.showOperators}
            onClick={() => drafts.updateCompiler({ showOperators: !compiler.showOperators })}
          >
            公共符号
          </Button>
          <Button
            size="sm"
            variant={compiler.showHistory ? 'primary' : 'ghost'}
            aria-pressed={compiler.showHistory}
            onClick={() => drafts.updateCompiler({ showHistory: !compiler.showHistory })}
          >
            <History className="h-3.5 w-3.5" aria-hidden="true" />
            <span>本次会话 ({compiler.sessionHistory.length})</span>
          </Button>
          <Button
            size="sm"
            variant="ghost"
            disabled={!compiler.rawInput && !compiler.outputText && !compiler.compiling}
            onClick={handleClearWorkspace}
          >
            <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
            <span>清空工作区</span>
          </Button>
        </div>
      </div>

      {compiler.showOperators && (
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

      {compiler.showHistory && (
        <CompileHistoryDrawer
          records={compiler.sessionHistory}
          onSelect={(rec) => drafts.selectCompilerHistoryRecord(rec)}
          onClear={() => {
            drafts.clearCompilerSessionHistory();
            pushToast({ tone: 'info', title: '已清空本次会话编译历史' });
          }}
        />
      )}

      <div className="babel-hairline-panel space-y-3 p-3">
        <DomainPackSelector
          packs={domainPacks}
          selectedDomains={compiler.selectedDomains}
          loading={domainsQuery.loading}
          warning={domainWarning}
          error={domainError}
          onToggleDomain={handleToggleDomain}
          onRefresh={() => void domainsQuery.refetch({ silent: false })}
        />

        <div className="border-t border-[var(--border-subtle)] pt-2">
          <button
            type="button"
            onClick={() => drafts.updateCompiler({ showAdvanced: !compiler.showAdvanced })}
            aria-expanded={compiler.showAdvanced}
            className="inline-flex min-h-6 items-center gap-1.5 rounded-[4px] py-1 text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
          >
            <SlidersHorizontal className="h-3.5 w-3.5" aria-hidden="true" />
            <span>计数编码与盲读阅读器设置（默认继承方案 {profileName || 'default'}）</span>
          </button>

          {compiler.showAdvanced && (
            <div className="mt-2.5 grid grid-cols-1 gap-3 sm:grid-cols-3">
              <label className="block space-y-1">
                <span className="text-xs font-medium text-[var(--text-muted)]">目标 Token 编码</span>
                <select
                  aria-label="目标 Token 编码"
                  value={compiler.tokenEncoding}
                  onChange={(e) => {
                    if (compiler.compiling) drafts.abortCompilerStream(false, 'Token 编码已切换，已中止当前编译。');
                    drafts.updateCompiler({ tokenEncoding: e.target.value });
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
                  value={compiler.validationMode}
                  onChange={(e) => {
                    if (compiler.compiling) drafts.abortCompilerStream(false, '校验模式已切换，已中止当前编译。');
                    drafts.updateCompiler({ validationMode: e.target.value as '' | ValidationMode });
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
                  value={compiler.readerProfile}
                  disabled={compiler.validationMode !== 'blind'}
                  onChange={(e) => {
                    if (compiler.compiling) drafts.abortCompilerStream(false, '阅读器设置已更改，已中止当前编译。');
                    drafts.updateCompiler({ readerProfile: e.target.value });
                  }}
                  placeholder={compiler.validationMode === 'blind' ? '留空与编译方案相同' : '仅 blind 模式生效'}
                  className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)] disabled:opacity-50"
                />
              </label>
            </div>
          )}
        </div>
      </div>

      {workbenchMode === 'compare' ? (
        <PolicyComparePanel
          health={health}
          isOffline={isOffline}
          profileName={profileName}
          onApplySuggestedDomain={handleApplySuggestedDomain}
          onClearWorkspace={handleClearWorkspace}
          onOpenSettings={() => dispatchOpenSettingsEvent(onOpenSettings)}
          textareaRef={textareaRef}
        />
      ) : workbenchMode === 'ab-eval' ? (
        <ABComparePanel
          health={health}
          isOffline={isOffline}
          profileName={profileName}
          domainPacks={domainPacks}
          onClearWorkspace={handleClearWorkspace}
          onOpenSettings={() => dispatchOpenSettingsEvent(onOpenSettings)}
          textareaRef={textareaRef}
        />
      ) : (
      /* Dual-pane IDE workbench */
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
                onClick={() => void drafts.runCompilerAnalyze(compiler.rawInput, profileName, compiler.tokenEncoding)}
                disabled={isOffline || !compiler.rawInput.trim() || compiler.analyzing}
              >
                潜力诊断
              </Button>
              <Button
                size="sm"
                variant="ghost"
                onClick={handleClearWorkspace}
                disabled={!compiler.rawInput && !compiler.outputText}
              >
                <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
                <span>清空</span>
              </Button>
            </div>
          </div>

          <div className="flex flex-1 flex-col space-y-2.5 p-3">
            <CompileInsightBar
              analysis={compiler.analysis}
              analyzing={compiler.analyzing}
              analyzeError={compiler.analyzeError}
              routePreview={routePreview}
              selectedDomains={compiler.selectedDomains}
              onApplyDomain={handleApplySuggestedDomain}
            />

            <textarea
              id="compiler-raw-input"
              ref={textareaRef}
              value={compiler.rawInput}
              onChange={(e) => drafts.setCompilerInput(e.target.value)}
              onKeyDown={(e) => {
                if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
                  e.preventDefault();
                  void handleRunCompile(false);
                }
              }}
              rows={15}
              placeholder="在此输入或粘贴提示词、工作流规范、SOP 或 JSON Schema……（按 ⌘+Enter / Ctrl+Enter 立即编译）"
              className="min-h-[300px] w-full flex-1 resize-y rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
            />
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
            <div className="flex flex-wrap items-center gap-3">
              <label className="flex items-center gap-1.5 text-xs text-[var(--text-secondary)]">
                <span>策略</span>
                <select
                  aria-label="编译策略"
                  value={compiler.strategy}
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
                  checked={compiler.verify}
                  onChange={(e) => handleVerifyChange(e.target.checked)}
                  className="h-3.5 w-3.5 accent-[var(--accent-primary)]"
                />
                <span>严格校验</span>
              </label>
            </div>

            <div className="flex items-center gap-2">
              <span className="hidden font-mono text-xs text-[var(--text-faint)] sm:inline">⌘/Ctrl+↵</span>
              {compiler.compiling && (
                <Button size="sm" variant="danger" onClick={handleStopCompile}>
                  <Square className="h-3 w-3" aria-hidden="true" />
                  <span>
                    停止 (<CompileElapsedText startedAt={compiler.compileStartedAt} decimals={1} intervalMs={100} />)
                  </span>
                </Button>
              )}
              <Button
                size="sm"
                variant="secondary"
                disabled={isOffline || !compiler.rawInput.trim() || compiler.compiling}
                onClick={() => void handleRunCompile(true)}
              >
                <RefreshCw className="h-3.5 w-3.5" aria-hidden="true" />
                <span>重编译</span>
              </Button>
              <Button
                size="sm"
                variant="primary"
                disabled={isOffline || !compiler.rawInput.trim() || compiler.compiling}
                loading={compiler.compiling}
                onClick={() => void handleRunCompile(false)}
              >
                <Play className="h-3.5 w-3.5" aria-hidden="true" />
                <span>{compiler.compiling ? '编译中…' : '编译'}</span>
              </Button>
            </div>
          </div>
        </section>

        {/* Right pane: Babel 语义图输出 */}
        <section className="babel-hairline-panel flex flex-col overflow-hidden" aria-label="Babel 语义图输出工作区">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
            <div className="flex flex-wrap items-center gap-2">
              <Sparkles className="h-3.5 w-3.5 text-[var(--accent-fg)]" aria-hidden="true" />
              <label htmlFor="compiler-output-area" className="text-xs font-semibold text-[var(--text-primary)]">
                Babel 语义图输出
              </label>
              {!compiler.compiling && compiler.outputText && (
                isRejectedCompile ? (
                  <span className="font-mono text-xs text-[var(--status-error)]">· 校验未通过</span>
                ) : (
                  <span className="font-mono text-xs text-[var(--status-ok)]">· 已收敛</span>
                )
              )}
              {compiler.compileResult?.cache_hit && <StatusTag tone="cache" label="CACHE HIT" />}
              {compiler.compileResult?.strategy && (
                <StatusTag
                  tone="neutral"
                  label={RESULT_STRATEGY_LABELS[compiler.compileResult.strategy] || compiler.compileResult.strategy}
                />
              )}
              {typeof compiler.compileResult?.total_chunks === 'number' && compiler.compileResult.total_chunks > 0 && (
                <StatusTag
                  data-testid="chunk-adoption-tag"
                  tone={(compiler.compileResult.fallback_chunks ?? 0) > 0 ? 'warn' : 'ok'}
                  label={
                    (compiler.compileResult.fallback_chunks ?? 0) > 0
                      ? `分块采纳 ${compiler.compileResult.adopted_chunks ?? 0}/${compiler.compileResult.total_chunks}（回退 ${compiler.compileResult.fallback_chunks}）`
                      : `分块采纳 ${compiler.compileResult.adopted_chunks ?? 0}/${compiler.compileResult.total_chunks}`
                  }
                />
              )}
            </div>

            <div className="flex items-center gap-1.5">
              <Button
                size="sm"
                variant={compiler.showDiff ? 'primary' : 'ghost'}
                disabled={!compiler.outputText}
                aria-pressed={compiler.showDiff}
                onClick={() => drafts.updateCompiler({ showDiff: !compiler.showDiff })}
              >
                <GitCompare className="h-3.5 w-3.5" aria-hidden="true" />
                <span>{compiler.showDiff ? '返回文本' : 'Diff 对比'}</span>
              </Button>
              <Button
                size="sm"
                variant="secondary"
                disabled={!compiler.outputText}
                onClick={() => void handleCopyOutput()}
              >
                {copied ? (
                  <Check className="h-3.5 w-3.5 text-[var(--status-ok)]" aria-hidden="true" />
                ) : (
                  <ClipboardCopy className="h-3.5 w-3.5" aria-hidden="true" />
                )}
                <span>{copied ? '已复制' : '复制'}</span>
              </Button>
            </div>
          </div>

          <div className="flex flex-1 flex-col space-y-3 p-3">
            {compiler.compiling && (
              <div
                role="status"
                aria-live="polite"
                className="flex items-center justify-between gap-3 border-t border-b border-[var(--accent-primary)]/40 bg-[var(--accent-tint)] px-3 py-2 text-xs"
              >
                <div className="flex items-center gap-2">
                  <span className="h-2 w-2 animate-pulse rounded-[1px] bg-[var(--accent-cyan)]" aria-hidden="true" />
                  <span className="font-medium text-[var(--text-primary)]">{compiler.stageLabel || '编译中…'}</span>
                </div>
                <span className="font-mono text-xs text-[var(--text-secondary)] tabular-nums">
                  <CompileElapsedText startedAt={compiler.compileStartedAt} decimals={1} intervalMs={100} />
                </span>
              </div>
            )}

            {compiler.compileResult && origTok !== null && compTok !== null && (
              <div className="grid grid-cols-2 gap-3 border-t border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-2 font-mono text-xs tabular-nums sm:grid-cols-4">
                <div>
                  <div className="text-xs text-[var(--text-muted)]">
                    {isRejectedCompile ? '原文 / 候选 Token' : 'Token 压缩'}
                  </div>
                  <div className="mt-0.5 text-[var(--text-primary)]">
                    {isRejectedCompile ? `${origTok} / 候选 ${compTok}` : `${origTok} → ${compTok}`}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">
                    {isRejectedCompile ? '有效净缩减（未采纳）' : '文本净缩减（编译台）'}
                  </div>
                  <div
                    className={`mt-0.5 ${
                      isRejectedCompile
                        ? 'text-[var(--text-muted)]'
                        : deltaTok !== null && deltaTok > 0
                          ? 'text-[var(--status-ok)]'
                          : deltaTok !== null && deltaTok < 0
                            ? 'text-[var(--status-warn)]'
                            : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {isRejectedCompile
                      ? deltaTok !== null && deltaTok > 0
                        ? `0 tok（候选少 ${deltaTok} tok 未采纳）`
                        : '0 tok'
                      : deltaTok !== null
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
                  <div
                    className={`mt-0.5 ${
                      isRejectedCompile
                        ? 'text-[var(--text-muted)]'
                        : deltaTok !== null && deltaTok > 0
                          ? 'text-[var(--status-ok)]'
                          : 'text-[var(--text-secondary)]'
                    }`}
                  >
                    {isRejectedCompile
                      ? '0.0%（未采纳）'
                      : savedPct !== null
                        ? `${savedPct}%`
                        : compiler.compileResult.stats.compression_ratio || '—'}
                  </div>
                </div>
                <div>
                  <div className="text-xs text-[var(--text-muted)]">耗时 · 编码</div>
                  <div className="mt-0.5 text-[var(--text-secondary)]">
                    {compiler.compileResult.elapsed_ms} ms ·{' '}
                    {compiler.compileResult.stats.measurement_encoding || 'estimate'}
                  </div>
                </div>
                {typeof compiler.compileResult.total_chunks === 'number' &&
                  compiler.compileResult.total_chunks > 0 && (
                    <div
                      data-testid="chunk-adoption-summary"
                      className="col-span-2 border-t border-[var(--border-subtle)] pt-1.5 text-xs text-[var(--text-secondary)] sm:col-span-4"
                    >
                      分段并行采纳：{compiler.compileResult.adopted_chunks ?? 0}/{compiler.compileResult.total_chunks}{' '}
                      块
                      {(compiler.compileResult.fallback_chunks ?? 0) > 0
                        ? `（${compiler.compileResult.fallback_chunks} 块未通过门禁已自动原样回退）`
                        : '（全部分块均通过校验）'}
                    </div>
                  )}
              </div>
            )}

            {compiler.showDiff && compiler.outputText ? (
              <DiffViewer
                original={compiler.rawInput}
                compiled={compiler.outputText}
                originalLabel="原文 Prompt"
                compiledLabel={isRejectedCompile ? '未采纳候选' : 'Babel 语义图输出'}
                className="!border-0 !rounded-none !bg-[var(--bg-inset)]"
              />
            ) : (
              <textarea
                id="compiler-output-area"
                readOnly
                value={compiler.outputText}
                rows={15}
                placeholder="编译后的紧凑巴别语语义图将流式输出在此处……"
                className="min-h-[300px] w-full flex-1 resize-y rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
              />
            )}

            <ValidationBreakdown
              validation={compiler.validation}
              detailMessage={compiler.validationDetail}
              showSettingsAction={compiler.missingKeyFlag}
              onOpenSettings={() => dispatchOpenSettingsEvent(onOpenSettings)}
            />
          </div>
        </section>
      </div>
      )}
    </section>
  );
}

/**
 * Wraps with local DraftsProvider when mounted standalone (e.g. unit tests) so drafts still work,
 * while sharing the app-level DraftsProvider in production so drafts & streams survive tab switches!
 */
export default function CompilerPage(props: CompilerViewProps) {
  const existing = useOptionalDrafts();
  if (existing) {
    return <CompilerWorkspaceInner {...props} />;
  }
  return (
    <DraftsProvider>
      <CompilerWorkspaceInner {...props} />
    </DraftsProvider>
  );
}
