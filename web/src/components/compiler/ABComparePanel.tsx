import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertTriangle,
  Check,
  ClipboardCopy,
  Eye,
  EyeOff,
  FlaskConical,
  Play,
  Settings,
  ShieldCheck,
  Square,
  Terminal,
  Trash2,
} from 'lucide-react';
import { apiClient, BabelApiError, countCodePoints } from '../../api/client';
import type {
  ABEvalResponse,
  DomainPack,
  HealthResponse,
  ProxyProtocolId,
} from '../../api/types';
import { useOptionalDrafts } from '../../runtime/DraftsContext';
import { formatExactTokens, formatSignedUsd } from '../../shared/formatting/tokens';
import Button from '../ui/Button';
import DiffViewer from '../ui/DiffViewer';
import StatusTag, { type StatusTone } from '../ui/StatusTag';
import { useToast } from '../ui/ToastProvider';
import { estimateTokensQuick } from './CompileInsightBar';

export interface ABComparePanelProps {
  health?: HealthResponse | null;
  isOffline?: boolean;
  profileName?: string;
  domainPacks?: DomainPack[];
  initialText?: string;
  onClearWorkspace?: () => void;
  onOpenSettings?: () => void;
  textareaRef?: React.RefObject<HTMLTextAreaElement | null>;
}

const SAMPLE_QUESTIONS: Array<{ label: string; text: string }> = [
  {
    label: '提取禁止约束',
    text: '请逐条列出上述规范中所有必须严格遵守以及明确禁止（MUST NOT / NEVER / 严禁）的要求，不得遗漏任何编号、路径或参数名。',
  },
  {
    label: '生成检查清单',
    text: '请基于上述提示词生成一份可执行的验收检查清单，保留全部命令行参数、环境变量名与阈值数字。',
  },
  {
    label: '核对边界异常',
    text: '遇到配置缺失、鉴权失败或超时异常时，按上述规范应如何处理与降级？请给出精确步骤。',
  },
];

const PROTOCOL_PLACEHOLDERS: Record<ProxyProtocolId, { url: string; model: string }> = {
  openai: { url: 'https://api.openai.com/v1', model: 'gpt-4o-mini' },
  anthropic: { url: 'https://api.anthropic.com', model: 'claude-sonnet-4-20250514' },
  gemini: { url: 'https://generativelanguage.googleapis.com', model: 'gemini-2.5-flash' },
};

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

function defaultUpstreamProtocol(health?: HealthResponse | null): ProxyProtocolId {
  if (health?.profile?.upstream_anthropic?.trim()) return 'anthropic';
  if (health?.profile?.upstream_openai?.trim()) return 'openai';
  if (health?.profile?.upstream_gemini?.trim()) return 'gemini';
  return 'openai';
}

function configuredUpstreamUrlFor(protocol: ProxyProtocolId, health?: HealthResponse | null): string {
  if (protocol === 'anthropic') {
    return health?.profile?.upstream_anthropic?.trim() || health?.profile?.upstream_url?.trim() || '';
  }
  if (protocol === 'gemini') {
    return health?.profile?.upstream_gemini?.trim() || health?.profile?.upstream_url?.trim() || '';
  }
  return health?.profile?.upstream_openai?.trim() || health?.profile?.upstream_url?.trim() || '';
}

export function formatOverlapScorePct(score?: number): string {
  if (typeof score !== 'number' || !Number.isFinite(score) || score < 0) return '—';
  const pct = score <= 1 ? score * 100 : score;
  return `${Math.min(100, Math.max(0, pct)).toFixed(1)}%`;
}

function formatLatencyMs(ms?: number): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms < 0) return '—';
  if (ms === 0) return '<1 ms';
  return `${Math.round(ms)} ms`;
}

function isValidationRejected(status?: string): boolean {
  const norm = String(status || '').toLowerCase();
  return norm === 'failed' || norm === 'error';
}

function validationBadgeMeta(status?: string): { tone: StatusTone; label: string } {
  const norm = String(status || '').toLowerCase();
  if (norm === 'passed') return { tone: 'ok', label: '语义校验通过' };
  if (norm === 'failed') return { tone: 'error', label: '校验未通过' };
  if (norm === 'error') return { tone: 'error', label: '校验异常' };
  return { tone: 'neutral', label: norm ? status || '未校验' : '未校验' };
}

export default function ABComparePanel({
  health = null,
  isOffline = false,
  profileName = '',
  domainPacks = [],
  initialText = '',
  onClearWorkspace,
  onOpenSettings,
  textareaRef,
}: ABComparePanelProps) {
  const { pushToast } = useToast();
  const drafts = useOptionalDrafts();

  const [standaloneText, setStandaloneText] = useState(initialText);
  const promptText = drafts ? drafts.compiler.rawInput : standaloneText;
  const setPromptText = useCallback(
    (next: string) => {
      if (drafts) {
        drafts.setCompilerInput(next);
      } else {
        setStandaloneText(next);
      }
    },
    [drafts],
  );

  const [domain, setDomain] = useState<string>('');
  const [question, setQuestion] = useState<string>(SAMPLE_QUESTIONS[0].text);
  const [runUpstream, setRunUpstream] = useState<boolean>(false);
  const [upstreamProtocol, setUpstreamProtocol] = useState<ProxyProtocolId>(() => defaultUpstreamProtocol(health));
  const protocolTouchedRef = useRef(false);
  const [upstreamUrl, setUpstreamUrl] = useState<string>('');
  const [upstreamModel, setUpstreamModel] = useState<string>('');
  // SECURITY INVARIANT: upstream_api_key MUST remain strictly in React local state only.
  // Never persist to localStorage, sessionStorage, DraftsContext, or URL.
  const [upstreamApiKey, setUpstreamApiKey] = useState<string>('');
  const [showKey, setShowKey] = useState<boolean>(false);

  const [running, setRunning] = useState<boolean>(false);
  const [result, setResult] = useState<ABEvalResponse | null>(null);
  const [evalError, setEvalError] = useState<string>('');
  const [missingKeyError, setMissingKeyError] = useState<boolean>(false);
  const [evaluatedSnapshot, setEvaluatedSnapshot] = useState<{ text: string; question: string } | null>(null);
  const [promptView, setPromptView] = useState<'side-by-side' | 'diff'>('side-by-side');
  const [replyView, setReplyView] = useState<'side-by-side' | 'diff'>('side-by-side');
  const [copiedTarget, setCopiedTarget] = useState<'compiled' | 'orig_reply' | 'comp_reply' | null>(null);

  const abortRef = useRef<AbortController | null>(null);
  const seqRef = useRef(0);
  const copyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    if (!protocolTouchedRef.current && health?.profile) {
      setUpstreamProtocol(defaultUpstreamProtocol(health));
    }
  }, [health]);

  useEffect(() => {
    return () => {
      seqRef.current += 1;
      abortRef.current?.abort();
      abortRef.current = null;
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const codePointCount = useMemo(() => countCodePoints(promptText), [promptText]);
  const estimatedTokens = useMemo(
    () => (promptText.trim() ? estimateTokensQuick(promptText) : 0),
    [promptText],
  );

  const configuredUrl = configuredUpstreamUrlFor(upstreamProtocol, health);
  const domainOptions = useMemo(() => {
    const base = [
      { value: '', label: '自动匹配领域' },
      { value: 'code', label: 'code · Coding Agent / 代码规范' },
      { value: 'general', label: 'general · 通用指令' },
    ];
    const seen = new Set(base.map((o) => o.value));
    for (const pack of domainPacks) {
      if (!pack.name || pack.name === 'common' || seen.has(pack.name)) continue;
      seen.add(pack.name);
      base.push({
        value: pack.name,
        label: pack.label ? `${pack.name} · ${pack.label}` : pack.name,
      });
    }
    return base;
  }, [domainPacks]);

  const handleStop = useCallback(() => {
    seqRef.current += 1;
    abortRef.current?.abort();
    abortRef.current = null;
    setRunning(false);
  }, []);

  const handleRunEval = useCallback(async () => {
    if (!promptText.trim() || isOffline) return;

    const seq = ++seqRef.current;
    abortRef.current?.abort();
    const controller = new AbortController();
    abortRef.current = controller;

    setRunning(true);
    setEvalError('');
    setMissingKeyError(false);
    setCopiedTarget(null);

    const effectiveDomain =
      domain ||
      (drafts?.compiler.selectedDomains.find((d) => d && d !== 'common') ?? '');
    const effectiveProfile = profileName || health?.profile?.name || '';
    const trimmedQuestion = question.trim();
    const trimmedUrl = upstreamUrl.trim();
    const trimmedModel = upstreamModel.trim();
    const trimmedKey = upstreamApiKey.trim();

    try {
      const resp = await apiClient.compileABEval(
        {
          text: promptText,
          ...(effectiveDomain ? { domain: effectiveDomain } : {}),
          ...(effectiveProfile ? { profile: effectiveProfile } : {}),
          ...(trimmedQuestion ? { question: trimmedQuestion } : {}),
          run_upstream: runUpstream,
          ...(runUpstream
            ? {
                upstream_protocol: upstreamProtocol,
                ...(trimmedUrl ? { upstream_url: trimmedUrl } : {}),
                ...(trimmedModel ? { upstream_model: trimmedModel } : {}),
                ...(trimmedKey ? { upstream_api_key: trimmedKey } : {}),
              }
            : {}),
        },
        controller.signal,
      );

      if (seq !== seqRef.current || controller.signal.aborted) return;

      setResult(resp);
      setEvaluatedSnapshot({ text: promptText, question: trimmedQuestion });
      const rejected = isValidationRejected(resp.validation?.status);
      if (resp.upstream_error) {
        pushToast({
          tone: 'warn',
          title: rejected ? '编译候选未通过校验门禁，且上游 A/B 调用失败' : '编译已完成，但上游 A/B 调用失败',
          description: resp.upstream_error,
        });
      } else if (rejected) {
        pushToast({
          tone: 'warn',
          title: '编译候选未通过校验门禁，请查看右侧问题明细',
          description: resp.upstream_ran
            ? `0 tok（候选未采纳）· 重合度 ${formatOverlapScorePct(resp.overlap_score)} · ${resp.compile_ms} ms`
            : `0 tok（候选未采纳）· ${resp.compile_ms} ms`,
        });
      } else if (resp.upstream_ran) {
        pushToast({
          tone: 'ok',
          title: '真实 A/B 保真对比完成',
          description: `省 ${formatExactTokens(resp.saved_tokens)} tok (${resp.saved_pct.toFixed(1)}%) · 重合度 ${formatOverlapScorePct(resp.overlap_score)}`,
        });
      } else {
        pushToast({
          tone: 'ok',
          title: 'A/B 编译评测完成',
          description: `省 ${formatExactTokens(resp.saved_tokens)} tok (${resp.saved_pct.toFixed(1)}%) · ${resp.compile_ms} ms`,
        });
      }
    } catch (err) {
      if (seq !== seqRef.current || isAbortError(err)) return;
      const msg = err instanceof Error ? err.message : 'A/B 保真对比请求失败';
      const missingKey = isMissingApiKeyError(err);
      setEvalError(msg);
      setMissingKeyError(missingKey);
      pushToast({
        tone: 'error',
        title: missingKey ? '未配置编译模型 API Key' : 'A/B 保真对比失败',
        description: msg,
      });
    } finally {
      if (seq === seqRef.current) {
        abortRef.current = null;
        setRunning(false);
      }
    }
  }, [
    domain,
    drafts?.compiler.selectedDomains,
    health?.profile?.name,
    isOffline,
    profileName,
    promptText,
    pushToast,
    question,
    runUpstream,
    upstreamApiKey,
    upstreamModel,
    upstreamProtocol,
    upstreamUrl,
  ]);

  const handleCopyText = async (target: 'compiled' | 'orig_reply' | 'comp_reply', text: string, label: string) => {
    if (!text) return;
    try {
      if (!navigator.clipboard?.writeText) {
        throw new Error('clipboard_unavailable');
      }
      await navigator.clipboard.writeText(text);
      setCopiedTarget(target);
      pushToast({ tone: 'ok', title: `已复制${label}`, description: `${countCodePoints(text)} 字` });
      if (copyTimerRef.current !== null) window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        setCopiedTarget(null);
      }, 1500);
    } catch {
      setCopiedTarget(null);
      pushToast({
        tone: 'error',
        title: '复制失败',
        description: '当前环境不支持剪贴板写入，请手动选中文本复制。',
      });
    }
  };

  const handleClear = () => {
    handleStop();
    setResult(null);
    setEvalError('');
    setMissingKeyError(false);
    setEvaluatedSnapshot(null);
    if (onClearWorkspace) {
      onClearWorkspace();
    } else {
      setPromptText('');
    }
  };

  const isStale = Boolean(
    result &&
      evaluatedSnapshot &&
      (evaluatedSnapshot.text !== promptText || (runUpstream && evaluatedSnapshot.question !== question.trim())),
  );

  const hasChunkTelemetry =
    result !== null && typeof result.total_chunks === 'number' && result.total_chunks > 0;
  const adoptedChunks = result?.adopted_chunks ?? 0;
  const fallbackChunks = result?.fallback_chunks ?? 0;
  const totalChunks = result?.total_chunks ?? 0;

  const hasUpstreamReplies = Boolean(
    result && (result.upstream_ran || result.orig_reply || result.comp_reply),
  );
  const latencyDeltaMs =
    typeof result?.orig_latency_ms === 'number' && typeof result?.comp_latency_ms === 'number'
      ? Math.round(result.comp_latency_ms - result.orig_latency_ms)
      : null;

  const isRejectedCompile = isValidationRejected(result?.validation?.status);
  const validationMeta = validationBadgeMeta(result?.validation?.status);

  const safeSavedPct =
    result && typeof result.saved_pct === 'number' && Number.isFinite(result.saved_pct)
      ? result.saved_pct
      : 0;

  return (
    <div data-testid="ab-compare-panel" className="space-y-4">
      {/* Input & Configuration Panel */}
      <section className="babel-hairline-panel overflow-hidden" aria-label="真实 A/B 保真对比配置">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
          <div className="flex flex-wrap items-center gap-2">
            <FlaskConical className="h-3.5 w-3.5 text-[var(--accent-cyan)]" aria-hidden="true" />
            <label htmlFor="ab-eval-prompt-input" className="text-xs font-semibold text-[var(--text-primary)]">
              真实 A/B 保真对比（原文 vs 巴别语压缩）
            </label>
            <span
              data-testid="ab-codepoint-counter"
              className="font-mono text-xs text-[var(--text-muted)] tabular-nums"
            >
              {codePointCount} 字 · ~{estimatedTokens} tok
            </span>
          </div>

          <Button
            size="sm"
            variant="ghost"
            disabled={!promptText && !result && !running}
            onClick={handleClear}
          >
            <Trash2 className="h-3.5 w-3.5" aria-hidden="true" />
            <span>清空</span>
          </Button>
        </div>

        <div className="space-y-3 p-3">
          <textarea
            id="ab-eval-prompt-input"
            ref={textareaRef}
            value={promptText}
            onChange={(e) => setPromptText(e.target.value)}
            onKeyDown={(e) => {
              if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
                e.preventDefault();
                void handleRunEval();
              }
            }}
            rows={8}
            placeholder="在此输入待验证的系统提示词、AGENTS.md / CLAUDE.md 规则或工具说明（⌘/Ctrl+Enter 开始对比）……"
            className="min-h-[168px] w-full resize-y rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
          />

          {/* Domain + Probe Question */}
          <div className="grid grid-cols-1 gap-3 border-t border-[var(--border-subtle)] pt-3 lg:grid-cols-3">
            <label className="block space-y-1">
              <span className="text-xs font-medium text-[var(--text-secondary)]">编译领域 (domain)</span>
              <select
                aria-label="A/B 编译领域"
                disabled={running}
                value={domain}
                onChange={(e) => setDomain(e.target.value)}
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
              >
                {domainOptions.map((opt) => (
                  <option key={opt.value} value={opt.value}>
                    {opt.label}
                  </option>
                ))}
              </select>
            </label>

            <div className="space-y-1 lg:col-span-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <label
                  htmlFor="ab-eval-question-input"
                  className="text-xs font-medium text-[var(--text-secondary)]"
                >
                  A/B 实测提问 (question)
                </label>
                <div className="flex flex-wrap items-center gap-1">
                  {SAMPLE_QUESTIONS.map((sample) => (
                    <button
                      key={sample.label}
                      type="button"
                      disabled={running}
                      onClick={() => setQuestion(sample.text)}
                      className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 py-0.5 text-xs text-[var(--text-secondary)] hover:border-[var(--accent-primary)] hover:text-[var(--text-primary)]"
                    >
                      {sample.label}
                    </button>
                  ))}
                </div>
              </div>
              <input
                id="ab-eval-question-input"
                type="text"
                aria-label="A/B 实测提问"
                disabled={running}
                value={question}
                onChange={(e) => setQuestion(e.target.value)}
                placeholder="发送给 Arm A（原文）与 Arm B（压缩后）的同一道验证提问……"
                className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
              />
            </div>
          </div>

          {/* Live Upstream Dual-Arm Switch & Ephemeral Key Controls */}
          <div className="space-y-3 border-t border-[var(--border-subtle)] pt-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <label className="inline-flex items-center gap-2 text-xs font-medium text-[var(--text-primary)]">
                <input
                  type="checkbox"
                  aria-label="运行真实上游模型 A/B 回复对比"
                  disabled={running}
                  checked={runUpstream}
                  onChange={(e) => setRunUpstream(e.target.checked)}
                  className="h-4 w-4 accent-[var(--accent-primary)]"
                />
                <span>运行真实上游模型 A/B 回复对比 (run_upstream)</span>
              </label>
              <StatusTag
                tone={runUpstream ? 'info' : 'local'}
                label={runUpstream ? '将向 Role-1 上游发送 Arm A & Arm B' : '仅编译与门禁测算（零上游调用）'}
              />
            </div>

            {runUpstream && (
              <div
                data-testid="ab-upstream-config"
                className="space-y-2.5 border-t border-[var(--border-subtle)] pt-3"
              >
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
                  <label className="block space-y-1">
                    <span className="text-xs font-medium text-[var(--text-secondary)]">上游协议</span>
                    <select
                      aria-label="A/B 上游协议"
                      disabled={running}
                      value={upstreamProtocol}
                      onChange={(e) => {
                        protocolTouchedRef.current = true;
                        setUpstreamProtocol(e.target.value as ProxyProtocolId);
                      }}
                      className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2 font-mono text-xs text-[var(--text-primary)]"
                    >
                      <option value="openai">OpenAI (/v1)</option>
                      <option value="anthropic">Anthropic (/v1/messages)</option>
                      <option value="gemini">Gemini (/v1beta)</option>
                    </select>
                  </label>

                  <label className="block space-y-1">
                    <span className="text-xs font-medium text-[var(--text-secondary)]">上游地址（可选覆盖）</span>
                    <input
                      type="text"
                      aria-label="A/B 上游地址"
                      disabled={running}
                      value={upstreamUrl}
                      onChange={(e) => setUpstreamUrl(e.target.value)}
                      placeholder={configuredUrl || PROTOCOL_PLACEHOLDERS[upstreamProtocol].url}
                      className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
                    />
                  </label>

                  <label className="block space-y-1">
                    <span className="text-xs font-medium text-[var(--text-secondary)]">上游模型</span>
                    <input
                      type="text"
                      aria-label="A/B 上游模型"
                      disabled={running}
                      value={upstreamModel}
                      onChange={(e) => setUpstreamModel(e.target.value)}
                      placeholder={PROTOCOL_PLACEHOLDERS[upstreamProtocol].model}
                      className="h-8 w-full rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
                    />
                  </label>

                  <div className="space-y-1">
                    <label
                      htmlFor="ab-upstream-api-key"
                      className="block text-xs font-medium text-[var(--text-secondary)]"
                    >
                      上游 API Key（一次性）
                    </label>
                    <div className="flex items-center">
                      <input
                        id="ab-upstream-api-key"
                        type={showKey ? 'text' : 'password'}
                        aria-label="上游 API Key"
                        autoComplete="off"
                        spellCheck={false}
                        disabled={running}
                        value={upstreamApiKey}
                        onChange={(e) => setUpstreamApiKey(e.target.value)}
                        placeholder="sk-..."
                        className="h-8 min-w-0 flex-1 rounded-l-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 font-mono text-xs text-[var(--text-primary)] placeholder:text-[var(--text-faint)]"
                      />
                      <button
                        type="button"
                        disabled={running}
                        onClick={() => setShowKey((v) => !v)}
                        aria-label={showKey ? '隐藏上游 API Key' : '显示上游 API Key'}
                        className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-r-[4px] border border-l-0 border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                      >
                        {showKey ? (
                          <EyeOff className="h-3.5 w-3.5" aria-hidden="true" />
                        ) : (
                          <Eye className="h-3.5 w-3.5" aria-hidden="true" />
                        )}
                      </button>
                    </div>
                  </div>
                </div>

                <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--text-muted)]">
                  <span data-testid="ab-upstream-key-hint" className="inline-flex items-center gap-1.5">
                    <ShieldCheck className="h-3.5 w-3.5 shrink-0 text-[var(--accent-cyan)]" aria-hidden="true" />
                    <span>仅本次请求内存透传，绝不保存，也不会借用编译模型 Key</span>
                  </span>
                  {upstreamApiKey && (
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={running}
                      onClick={() => setUpstreamApiKey('')}
                    >
                      清空内存 Key
                    </Button>
                  )}
                </div>
              </div>
            )}
          </div>
        </div>

        {/* Action Footer */}
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
          <span className="font-mono text-xs text-[var(--text-muted)]">
            {runUpstream
              ? `端点 POST /api/compile/ab-eval · 协议 ${upstreamProtocol}${configuredUrl && !upstreamUrl.trim() ? ` (${configuredUrl})` : ''}`
              : '端点 POST /api/compile/ab-eval · 仅执行 Role-2 语义编译与门禁校验'}
          </span>

          <div className="flex items-center gap-2">
            {running && (
              <Button size="sm" variant="danger" onClick={handleStop}>
                <Square className="h-3 w-3" aria-hidden="true" />
                <span>停止评测</span>
              </Button>
            )}
            <Button
              size="sm"
              variant="primary"
              loading={running}
              disabled={isOffline || !promptText.trim() || running}
              onClick={() => void handleRunEval()}
            >
              <Play className="h-3.5 w-3.5" aria-hidden="true" />
              <span>{running ? 'A/B 评测中…' : '开始 A/B 保真对比'}</span>
            </Button>
          </div>
        </div>
      </section>

      {isStale && (
        <div
          role="status"
          className="border-t border-b border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] px-3 py-2 text-xs text-[var(--status-warn)]"
        >
          提示词或实测提问已修改，下方结果为修改前的对比快照，请重新运行「开始 A/B 保真对比」。
        </div>
      )}

      {evalError && (
        <section
          role="alert"
          data-testid="ab-eval-error"
          className="babel-hairline-panel space-y-2 border-[var(--status-error)]/50 bg-[var(--status-error-tint)] p-3 text-xs text-[var(--status-error)]"
        >
          <div className="flex items-start gap-2">
            <AlertTriangle className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
            <div className="min-w-0 space-y-1">
              <div className="font-semibold text-[var(--text-primary)]">
                {missingKeyError ? '未配置编译模型 API Key' : 'A/B 保真对比执行失败'}
              </div>
              <p className="m-0 leading-relaxed text-[var(--text-secondary)]">{evalError}</p>
            </div>
          </div>
          {missingKeyError && onOpenSettings && (
            <div>
              <Button size="sm" variant="primary" onClick={onOpenSettings}>
                <Settings className="h-3.5 w-3.5" aria-hidden="true" />
                <span>前往配置 API Key</span>
              </Button>
            </div>
          )}
        </section>
      )}

      {/* Results */}
      {result && (
        <div data-testid="ab-eval-results" className="space-y-4">
          {/* 1. Summary KPI Strip */}
          <section className="babel-hairline-panel overflow-hidden" aria-label="A/B 评测指标汇总">
            <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] sm:grid-cols-2 sm:divide-x sm:divide-y-0 lg:grid-cols-4">
              <div className="space-y-1 p-3 font-mono text-xs tabular-nums">
                <div className="font-sans text-xs text-[var(--text-muted)]">
                  {isRejectedCompile ? '原文 / 候选 Token' : 'Token 压缩效果'}
                </div>
                <div className="text-sm font-semibold text-[var(--text-primary)]">
                  {isRejectedCompile
                    ? `${formatExactTokens(result.orig_tokens)} / 候选 ${formatExactTokens(result.comp_tokens)} tok`
                    : `${formatExactTokens(result.orig_tokens)} → ${formatExactTokens(result.comp_tokens)} tok`}
                </div>
                <div
                  data-testid="ab-token-savings"
                  className={
                    isRejectedCompile
                      ? 'text-[var(--text-muted)]'
                      : result.saved_tokens > 0
                        ? 'font-semibold text-[var(--status-ok)]'
                        : 'text-[var(--text-secondary)]'
                  }
                >
                  {isRejectedCompile
                    ? '0 tok（候选未通过门禁，未采纳）'
                    : result.saved_tokens > 0
                      ? `省 ${formatExactTokens(result.saved_tokens)} tok (${safeSavedPct.toFixed(1)}%)`
                      : `0 tok (${safeSavedPct.toFixed(1)}%)`}
                </div>
              </div>

              <div className="space-y-1 p-3 font-mono text-xs tabular-nums">
                <div className="font-sans text-xs text-[var(--text-muted)]">编译耗时与分块采纳</div>
                <div className="text-sm font-semibold text-[var(--text-primary)]">
                  {formatLatencyMs(result.compile_ms)}
                </div>
                {hasChunkTelemetry ? (
                  <div
                    data-testid="ab-chunk-adoption"
                    className={
                      fallbackChunks > 0 ? 'text-[var(--status-warn)]' : 'text-[var(--status-ok)]'
                    }
                  >
                    分块采纳 {adoptedChunks}/{totalChunks}
                    {fallbackChunks > 0 ? `（${fallbackChunks} 块回退）` : '（全部通过）'}
                  </div>
                ) : (
                  <div className="font-sans text-xs text-[var(--text-muted)]">单块完整编译</div>
                )}
              </div>

              <div className="space-y-1 p-3 text-xs">
                <div className="text-xs text-[var(--text-muted)]">语义门禁校验</div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <StatusTag tone={validationMeta.tone} label={validationMeta.label} />
                  {result.validation?.method && (
                    <span className="font-mono text-xs text-[var(--text-muted)]">
                      {result.validation.method}
                    </span>
                  )}
                </div>
                {result.validation?.summary && (
                  <div className="line-clamp-2 text-xs text-[var(--text-secondary)]">
                    {result.validation.summary}
                  </div>
                )}
              </div>

              <div className="space-y-1 p-3 font-mono text-xs tabular-nums">
                <div className="font-sans text-xs text-[var(--text-muted)]">上游回复保真与净成本差</div>
                {result.upstream_ran ? (
                  <>
                    <div
                      data-testid="ab-overlap-score"
                      className="text-sm font-semibold text-[var(--accent-cyan)]"
                    >
                      重合度 {formatOverlapScorePct(result.overlap_score)}
                    </div>
                    <div className="flex flex-wrap items-center gap-x-2 text-xs text-[var(--text-secondary)]">
                      {typeof result.net_usd_delta === 'number' && Number.isFinite(result.net_usd_delta) && (
                        <span
                          data-testid="ab-net-usd-delta"
                          className={
                            isRejectedCompile
                              ? 'text-[var(--text-muted)]'
                              : result.net_usd_delta >= 0
                                ? 'text-[var(--status-ok)]'
                                : 'text-[var(--status-warn)]'
                          }
                        >
                          净差额 {result.net_usd_delta >= 0 ? '+' : ''}
                          {formatSignedUsd(result.net_usd_delta, 5)}
                        </span>
                      )}
                      {latencyDeltaMs !== null && (
                        <span>
                          延迟差 {latencyDeltaMs >= 0 ? `+${latencyDeltaMs}` : latencyDeltaMs} ms
                        </span>
                      )}
                    </div>
                  </>
                ) : (
                  <div className="font-sans text-xs text-[var(--text-muted)]">
                    {result.upstream_error ? '上游调用失败（已保留编译结果）' : '未启用上游实测'}
                  </div>
                )}
              </div>
            </div>

            {result.validation?.issues && result.validation.issues.length > 0 && (
              <div className="border-t border-[var(--border-hairline)] bg-[var(--bg-inset)] px-3 py-2 text-xs">
                <div className="font-medium text-[var(--status-warn)]">门禁校验提示：</div>
                <ul className="m-0 mt-1 list-disc space-y-0.5 pl-4 font-mono text-xs text-[var(--status-warn)]">
                  {result.validation.issues.map((issue, idx) => (
                    <li key={idx}>{issue}</li>
                  ))}
                </ul>
              </div>
            )}

            {result.upstream_error && (
              <div
                role="alert"
                data-testid="ab-upstream-error"
                className="flex items-start gap-2 border-t border-[var(--status-warn)]/40 bg-[var(--status-warn-tint)] px-3 py-2 text-xs text-[var(--status-warn)]"
              >
                <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                <span>上游实测调用未完成：{result.upstream_error}</span>
              </div>
            )}
          </section>

          {/* 2. Prompt Comparison (Original vs Compiled) */}
          <section className="babel-hairline-panel overflow-hidden" aria-label="原文与压缩 Prompt 对照">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
              <div className="flex flex-wrap items-center gap-2">
                <Terminal className="h-3.5 w-3.5 text-[var(--accent-cyan)]" aria-hidden="true" />
                <span className="text-xs font-semibold text-[var(--text-primary)]">
                  Prompt 压缩前后对照
                </span>
                <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                  {isRejectedCompile
                    ? `${formatExactTokens(result.orig_tokens)} / 候选 ${formatExactTokens(result.comp_tokens)} tok`
                    : `${formatExactTokens(result.orig_tokens)} → ${formatExactTokens(result.comp_tokens)} tok`}
                </span>
              </div>

              <div className="flex flex-wrap items-center gap-2">
                <div
                  role="group"
                  aria-label="Prompt 对照视图切换"
                  className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
                >
                  {(
                    [
                      { id: 'side-by-side', label: '并排文本' },
                      { id: 'diff', label: 'Diff 差异' },
                    ] as const
                  ).map((opt) => {
                    const active = promptView === opt.id;
                    return (
                      <button
                        key={opt.id}
                        type="button"
                        aria-pressed={active}
                        onClick={() => setPromptView(opt.id)}
                        className={[
                          'rounded-[4px] border px-2 py-0.5 text-xs font-medium transition-colors',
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

                <Button
                  size="sm"
                  variant="secondary"
                  disabled={!result.compiled}
                  onClick={() => void handleCopyText('compiled', result.compiled, '压缩后 Prompt')}
                >
                  {copiedTarget === 'compiled' ? (
                    <Check className="h-3.5 w-3.5 text-[var(--status-ok)]" aria-hidden="true" />
                  ) : (
                    <ClipboardCopy className="h-3.5 w-3.5" aria-hidden="true" />
                  )}
                  <span>{copiedTarget === 'compiled' ? '已复制' : '复制压缩文本'}</span>
                </Button>
              </div>
            </div>

            {promptView === 'diff' ? (
              <DiffViewer
                original={result.original}
                compiled={result.compiled}
                originalLabel={`Arm A · 原文 Prompt (${formatExactTokens(result.orig_tokens)} tok)`}
                compiledLabel={
                  isRejectedCompile
                    ? `Arm B · 未采纳候选 (${formatExactTokens(result.comp_tokens)} tok)`
                    : `Arm B · 巴别语压缩 (${formatExactTokens(result.comp_tokens)} tok)`
                }
                className="!border-0 !rounded-none !bg-[var(--bg-inset)]"
              />
            ) : (
              <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] lg:grid-cols-2 lg:divide-x lg:divide-y-0">
                <div className="min-w-0">
                  <div className="border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-1.5 font-mono text-xs text-[var(--text-muted)]">
                    Arm A · 原文 Prompt（{formatExactTokens(result.orig_tokens)} tok）
                  </div>
                  <pre className="m-0 max-h-72 overflow-auto bg-[var(--bg-inset)] p-3 font-mono text-xs leading-relaxed text-[var(--text-secondary)] whitespace-pre-wrap break-words">
                    {result.original}
                  </pre>
                </div>
                <div className="min-w-0">
                  <div className="border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-1.5 font-mono text-xs text-[var(--text-muted)]">
                    {isRejectedCompile
                      ? `Arm B · 未采纳候选（${formatExactTokens(result.comp_tokens)} tok）`
                      : `Arm B · 巴别语压缩（${formatExactTokens(result.comp_tokens)} tok）`}
                  </div>
                  <pre className="m-0 max-h-72 overflow-auto bg-[var(--bg-inset)] p-3 font-mono text-xs leading-relaxed text-[var(--text-primary)] whitespace-pre-wrap break-words">
                    {result.compiled}
                  </pre>
                </div>
              </div>
            )}
          </section>

          {/* 3. Live Upstream Replies Comparison (Arm A vs Arm B) */}
          {hasUpstreamReplies && (
            <section
              data-testid="ab-upstream-replies"
              className="babel-hairline-panel overflow-hidden"
              aria-label="上游真实回复 A/B 对照"
            >
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-3 py-2">
                <div className="flex flex-wrap items-center gap-2">
                  <ShieldCheck className="h-3.5 w-3.5 text-[var(--status-ok)]" aria-hidden="true" />
                  <span className="text-xs font-semibold text-[var(--text-primary)]">
                    上游真实回复对照（Arm A 原文 vs Arm B 压缩）
                  </span>
                  {typeof result.overlap_score === 'number' && (
                    <StatusTag tone="info" label={`重合度 ${formatOverlapScorePct(result.overlap_score)}`} />
                  )}
                  {typeof result.orig_prompt_tokens === 'number' &&
                    typeof result.comp_prompt_tokens === 'number' && (
                      <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
                        上游实报 Prompt：{formatExactTokens(result.orig_prompt_tokens)} →{' '}
                        {formatExactTokens(result.comp_prompt_tokens)} tok
                      </span>
                    )}
                </div>

                <div
                  role="group"
                  aria-label="回复对照视图切换"
                  className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
                >
                  {(
                    [
                      { id: 'side-by-side', label: '并排回复' },
                      { id: 'diff', label: '回复差异 Diff' },
                    ] as const
                  ).map((opt) => {
                    const active = replyView === opt.id;
                    return (
                      <button
                        key={opt.id}
                        type="button"
                        aria-pressed={active}
                        onClick={() => setReplyView(opt.id)}
                        className={[
                          'rounded-[4px] border px-2 py-0.5 text-xs font-medium transition-colors',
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

              {replyView === 'diff' ? (
                <DiffViewer
                  original={result.orig_reply || ''}
                  compiled={result.comp_reply || ''}
                  originalLabel={`Arm A · 原文回复 (${formatLatencyMs(result.orig_latency_ms)})`}
                  compiledLabel={`Arm B · 压缩后回复 (${formatLatencyMs(result.comp_latency_ms)})`}
                  className="!border-0 !rounded-none !bg-[var(--bg-inset)]"
                />
              ) : (
                <div className="grid grid-cols-1 divide-y divide-[var(--border-hairline)] lg:grid-cols-2 lg:divide-x lg:divide-y-0">
                  <div data-testid="ab-arm-a-reply" className="min-w-0">
                    <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-1.5 font-mono text-xs">
                      <span className="font-sans font-semibold text-[var(--text-primary)]">
                        Arm A · 原文 Prompt 回复
                      </span>
                      <div className="flex items-center gap-2 text-[var(--text-muted)] tabular-nums">
                        <span>{formatLatencyMs(result.orig_latency_ms)}</span>
                        {typeof result.orig_prompt_tokens === 'number' && (
                          <span>{formatExactTokens(result.orig_prompt_tokens)} tok</span>
                        )}
                        <Button
                          size="sm"
                          variant="ghost"
                          disabled={!result.orig_reply}
                          onClick={() => void handleCopyText('orig_reply', result.orig_reply || '', 'Arm A 回复')}
                        >
                          {copiedTarget === 'orig_reply' ? (
                            <Check className="h-3 w-3 text-[var(--status-ok)]" aria-hidden="true" />
                          ) : (
                            <ClipboardCopy className="h-3 w-3" aria-hidden="true" />
                          )}
                          <span>{copiedTarget === 'orig_reply' ? '已复制' : '复制'}</span>
                        </Button>
                      </div>
                    </div>
                    <div className="max-h-96 min-h-[160px] overflow-auto bg-[var(--bg-inset)] p-3 text-xs leading-relaxed text-[var(--text-secondary)] whitespace-pre-wrap break-words">
                      {result.orig_reply || '（上游未返回文本内容）'}
                    </div>
                  </div>

                  <div data-testid="ab-arm-b-reply" className="min-w-0">
                    <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-1.5 font-mono text-xs">
                      <span className="font-sans font-semibold text-[var(--text-primary)]">
                        Arm B · 压缩 Prompt 回复
                      </span>
                      <div className="flex items-center gap-2 text-[var(--text-muted)] tabular-nums">
                        <span>{formatLatencyMs(result.comp_latency_ms)}</span>
                        {typeof result.comp_prompt_tokens === 'number' && (
                          <span>{formatExactTokens(result.comp_prompt_tokens)} tok</span>
                        )}
                        <Button
                          size="sm"
                          variant="ghost"
                          disabled={!result.comp_reply}
                          onClick={() => void handleCopyText('comp_reply', result.comp_reply || '', 'Arm B 回复')}
                        >
                          {copiedTarget === 'comp_reply' ? (
                            <Check className="h-3 w-3 text-[var(--status-ok)]" aria-hidden="true" />
                          ) : (
                            <ClipboardCopy className="h-3 w-3" aria-hidden="true" />
                          )}
                          <span>{copiedTarget === 'comp_reply' ? '已复制' : '复制'}</span>
                        </Button>
                      </div>
                    </div>
                    <div className="max-h-96 min-h-[160px] overflow-auto bg-[var(--bg-inset)] p-3 text-xs leading-relaxed text-[var(--text-primary)] whitespace-pre-wrap break-words">
                      {result.comp_reply || '（上游未返回文本内容）'}
                    </div>
                  </div>
                </div>
              )}
            </section>
          )}
        </div>
      )}
    </div>
  );
}
