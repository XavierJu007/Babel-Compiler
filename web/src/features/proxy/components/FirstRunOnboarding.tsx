import { useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertCircle,
  Bot,
  Check,
  Code2,
  Copy,
  Cpu,
  Globe,
  Laptop,
  Settings,
  Sparkles,
  Stethoscope,
  Terminal,
} from 'lucide-react';
import { apiClient } from '../../../api/client';
import type {
  HealthResponse,
  ProbeResult,
  ProxyProtocolId,
  ProxySetupInfo,
  TestUpstreamResponse,
} from '../../../api/types';
import ClientOnboardingPanel from '../../../components/proxy/ClientOnboardingPanel';
import { copyToClipboard } from '../../../components/proxy/formatters';
import Button from '../../../components/ui/Button';
import StatusTag, { type StatusTone } from '../../../components/ui/StatusTag';
import { useToast } from '../../../components/ui/ToastProvider';
import { useRuntime } from '../../../runtime/RuntimeContext';
import {
  buildAiSetupPrompt,
  resolveInstanceContext,
  type AiClientTarget,
} from '../../../shared/formatting/instance';
import ProxyDiagnosticsPanel from './ProxyDiagnosticsPanel';

export interface FirstRunOnboardingProps {
  health: HealthResponse | null;
  setup?: ProxySetupInfo | null;
  onNavigate?: (tab: string) => void;
  onTrafficProbeDone?: () => void;
}

interface UpstreamProbeOutcome {
  status: 'passed' | 'failed';
  data?: TestUpstreamResponse;
  error?: string;
}

interface CompilerProbeOutcome {
  status: 'passed' | 'failed';
  data?: ProbeResult;
  error?: string;
}

const CLIENT_OPTIONS: Array<{
  id: AiClientTarget;
  label: string;
  protocol: ProxyProtocolId;
  icon: React.ReactNode;
}> = [
  { id: 'claude', label: 'Claude Code', protocol: 'anthropic', icon: <Terminal className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'codex', label: 'Codex', protocol: 'openai', icon: <Terminal className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'gemini', label: 'Gemini', protocol: 'gemini', icon: <Sparkles className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'desktop', label: 'Desktop', protocol: 'openai', icon: <Laptop className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'sdk', label: 'SDK', protocol: 'openai', icon: <Code2 className="h-3.5 w-3.5" aria-hidden="true" /> },
];

function stepBadgeClasses(state: 'passed' | 'failed' | 'warn' | 'optional' | 'active' | 'untested'): string {
  switch (state) {
    case 'passed':
      return 'border-[var(--status-ok-border,var(--status-ok))] bg-[var(--status-ok-tint)] text-[var(--status-ok)]';
    case 'failed':
      return 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]';
    case 'warn':
      return 'border-[var(--status-warn)] bg-[var(--status-warn-tint)] text-[var(--status-warn)]';
    case 'optional':
      return 'border-[var(--border-hairline)] bg-[var(--status-local-tint)] text-[var(--status-local)]';
    case 'active':
      return 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--accent-fg)]';
    default:
      return 'border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-muted)]';
  }
}

export default function FirstRunOnboarding({
  health,
  setup,
  onNavigate,
  onTrafficProbeDone,
}: FirstRunOnboardingProps) {
  const { pushToast } = useToast();
  const { isOffline, health: runtimeHealth } = useRuntime();
  const [selectedClient, setSelectedClient] = useState<AiClientTarget>('claude');
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [showAiPrompt, setShowAiPrompt] = useState(false);
  const [showDiagnostics, setShowDiagnostics] = useState(false);
  const [showFullGuide, setShowFullGuide] = useState(false);

  const [upstreamBusyByProto, setUpstreamBusyByProto] = useState<Partial<Record<ProxyProtocolId, boolean>>>({});
  const [upstreamProbes, setUpstreamProbes] = useState<Partial<Record<ProxyProtocolId, UpstreamProbeOutcome>>>({});
  const [compilerBusy, setCompilerBusy] = useState(false);
  const [compilerProbe, setCompilerProbe] = useState<CompilerProbeOutcome | null>(null);

  const copyTimerRef = useRef<number | null>(null);
  const mountedRef = useRef(true);
  const upstreamControllersRef = useRef<Partial<Record<ProxyProtocolId, AbortController>>>({});
  const upstreamSeqRef = useRef<Record<ProxyProtocolId, number>>({ anthropic: 0, openai: 0, gemini: 0 });
  const compilerControllerRef = useRef<AbortController | null>(null);
  const compilerSeqRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    const upstreamControllers = upstreamControllersRef.current;
    return () => {
      mountedRef.current = false;
      for (const proto of Object.keys(upstreamControllers) as ProxyProtocolId[]) {
        upstreamControllers[proto]?.abort();
        delete upstreamControllers[proto];
      }
      compilerControllerRef.current?.abort();
      compilerControllerRef.current = null;
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
        copyTimerRef.current = null;
      }
    };
  }, []);

  const ctx = useMemo(() => resolveInstanceContext(health), [health]);
  const clientMeta = CLIENT_OPTIONS.find((c) => c.id === selectedClient) ?? CLIENT_OPTIONS[0];

  const upstreamUrls = {
    anthropic:
      setup?.upstream_profile?.anthropic_url ||
      setup?.upstream_anthropic ||
      health?.upstream_profile?.anthropic_url ||
      health?.profile?.upstream_anthropic ||
      '',
    openai:
      setup?.upstream_profile?.openai_url ||
      setup?.upstream_openai ||
      health?.upstream_profile?.openai_url ||
      health?.profile?.upstream_openai ||
      '',
    gemini:
      setup?.upstream_profile?.gemini_url ||
      setup?.upstream_gemini ||
      health?.upstream_profile?.gemini_url ||
      health?.profile?.upstream_gemini ||
      '',
  };

  const activeUpstreamLabel =
    clientMeta.protocol === 'anthropic'
      ? 'Anthropic 上游'
      : clientMeta.protocol === 'gemini'
        ? 'Gemini 上游'
        : 'OpenAI 上游';
  const activeUpstreamUrl = upstreamUrls[clientMeta.protocol];
  const activeUpstreamProbe = upstreamProbes[clientMeta.protocol] ?? null;

  const compilerProfile = setup?.compiler_profile ?? health?.compiler_profile ?? runtimeHealth?.compiler_profile;
  const compilerProfileHasKey = (compilerProfile as { has_api_key?: boolean } | undefined)?.has_api_key;
  const profileHasKey = (health?.profile as { has_api_key?: boolean } | undefined)?.has_api_key;
  const explicitCompilerStatus = health?.compiler_status ?? runtimeHealth?.compiler_status;
  const compilerConfigured =
    typeof compilerProfile?.configured === 'boolean'
      ? compilerProfile.configured
      : typeof compilerProfileHasKey === 'boolean'
        ? compilerProfileHasKey
        : typeof profileHasKey === 'boolean'
          ? profileHasKey
          : explicitCompilerStatus === 'ready';
  const compilerModelName =
    setup?.compiler_profile?.model || health?.compiler_profile?.model || health?.profile?.model || '';

  const primaryCommand = useMemo(() => {
    const preferEnv = ctx.topology === 'reverse_proxy' || ctx.topology === 'lan_remote';
    if (selectedClient === 'claude') {
      return preferEnv ? ctx.claudeEnvCmd : ctx.claudeWrapCmd;
    }
    if (selectedClient === 'codex') {
      return preferEnv ? ctx.codexEnvCmd : ctx.codexWrapCmd;
    }
    if (selectedClient === 'gemini') {
      return preferEnv ? ctx.geminiEnvCmd : ctx.geminiWrapCmd;
    }
    if (selectedClient === 'desktop') {
      return ctx.openaiBase;
    }
    return `client = OpenAI(base_url="${ctx.openaiBase}", api_key="<你的上游 API Key>")`;
  }, [ctx, selectedClient]);

  const secondaryEnvHint = useMemo(() => {
    if (selectedClient === 'claude') {
      return ctx.topology === 'reverse_proxy' || ctx.topology === 'lan_remote'
        ? `本机运行可用：${ctx.claudeWrapCmd}`
        : `或一键可逆接入：${ctx.claudeInstallCmd} · 或环境变量直连：${ctx.claudeEnvCmd}`;
    }
    if (selectedClient === 'codex') {
      return ctx.topology === 'reverse_proxy' || ctx.topology === 'lan_remote'
        ? `本机运行可用：${ctx.codexWrapCmd}`
        : `或一键可逆接入：${ctx.codexInstallCmd} · 或环境变量直连：${ctx.codexEnvCmd}`;
    }
    if (selectedClient === 'gemini') {
      return ctx.topology === 'reverse_proxy' || ctx.topology === 'lan_remote'
        ? `本机运行可用：${ctx.geminiWrapCmd}`
        : `或一键可逆接入：${ctx.geminiInstallCmd} · 或环境变量直连：${ctx.geminiEnvCmd}`;
    }
    if (selectedClient === 'desktop') {
      return `Anthropic 协议 Base URL：${ctx.origin}（API Key 与模型名保持不变）`;
    }
    return `Node.js SDK 同样只需将 baseURL 指向 ${ctx.openaiBase}`;
  }, [ctx, selectedClient]);

  const aiPrompt = useMemo(() => buildAiSetupPrompt(selectedClient, ctx), [ctx, selectedClient]);

  const handleCopy = async (key: string, label: string, text: string) => {
    const ok = await copyToClipboard(text);
    if (!ok) {
      pushToast({ title: `复制${label}失败`, tone: 'error' });
      return;
    }
    setCopiedKey(key);
    pushToast({ title: `已复制${label}`, tone: 'ok' });
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
    }
    copyTimerRef.current = window.setTimeout(() => {
      copyTimerRef.current = null;
      setCopiedKey((prev) => (prev === key ? null : prev));
    }, 1800);
  };

  const handleTestUpstream = async () => {
    const proto = clientMeta.protocol;
    const label = activeUpstreamLabel;
    if (upstreamControllersRef.current[proto]) {
      return;
    }
    const controller = new AbortController();
    const seq = ++upstreamSeqRef.current[proto];
    upstreamControllersRef.current[proto] = controller;
    setUpstreamBusyByProto((prev) => ({ ...prev, [proto]: true }));
    try {
      const res = await apiClient.testUpstream(
        {
          protocol: proto,
          profile_name: health?.profile?.name || undefined,
        },
        controller.signal,
      );
      if (!mountedRef.current || controller.signal.aborted || upstreamSeqRef.current[proto] !== seq) return;
      const status: 'passed' | 'failed' = res.ok ? 'passed' : 'failed';
      setUpstreamProbes((prev) => ({ ...prev, [proto]: { status, data: res } }));
      pushToast({
        title: res.ok
          ? res.auth_checked
            ? `${label}连通与认证通过`
            : `${label}网络可达`
          : `${label}连通失败`,
        description: res.detail,
        tone: res.ok ? 'ok' : 'error',
      });
    } catch (err) {
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        upstreamSeqRef.current[proto] !== seq ||
        (err instanceof DOMException && err.name === 'AbortError')
      ) {
        return;
      }
      const msg = err instanceof Error ? err.message : '测试上游连通失败';
      setUpstreamProbes((prev) => ({ ...prev, [proto]: { status: 'failed', error: msg } }));
      pushToast({ title: `${label}连通测试失败`, description: msg, tone: 'error' });
    } finally {
      if (upstreamControllersRef.current[proto] === controller) {
        delete upstreamControllersRef.current[proto];
      }
      if (mountedRef.current && upstreamSeqRef.current[proto] === seq) {
        setUpstreamBusyByProto((prev) => ({ ...prev, [proto]: false }));
      }
    }
  };

  const handleTestCompiler = async () => {
    if (compilerControllerRef.current) {
      return;
    }
    const controller = new AbortController();
    const seq = ++compilerSeqRef.current;
    compilerControllerRef.current = controller;
    setCompilerBusy(true);
    try {
      const res = await apiClient.testCompiler(
        {
          profile_name: health?.profile?.name || undefined,
        },
        controller.signal,
      );
      if (!mountedRef.current || controller.signal.aborted || compilerSeqRef.current !== seq) return;
      const status: 'passed' | 'failed' = res.ok ? 'passed' : 'failed';
      setCompilerProbe({ status, data: res });
      pushToast({
        title: res.ok ? '编译器模型探测通过' : '编译器模型探测失败',
        description: `${res.detail}${typeof res.latency_ms === 'number' ? ` · ${res.latency_ms} ms` : ''}`,
        tone: res.ok ? 'ok' : 'error',
      });
    } catch (err) {
      if (
        !mountedRef.current ||
        controller.signal.aborted ||
        compilerSeqRef.current !== seq ||
        (err instanceof DOMException && err.name === 'AbortError')
      ) {
        return;
      }
      const msg = err instanceof Error ? err.message : '探测编译器失败';
      setCompilerProbe({ status: 'failed', error: msg });
      pushToast({ title: '编译器模型探测失败', description: msg, tone: 'error' });
    } finally {
      if (compilerControllerRef.current === controller) {
        compilerControllerRef.current = null;
      }
      if (mountedRef.current && compilerSeqRef.current === seq) {
        setCompilerBusy(false);
      }
    }
  };

  const upstreamStepState: 'passed' | 'failed' | 'untested' = activeUpstreamProbe
    ? activeUpstreamProbe.status
    : 'untested';
  const upstreamTag: { tone: StatusTone; label: string } =
    activeUpstreamProbe?.status === 'passed'
      ? { tone: 'ok', label: activeUpstreamProbe.data?.auth_checked ? '连通已验证' : '上游可达' }
      : activeUpstreamProbe?.status === 'failed'
        ? { tone: 'error', label: '连通失败' }
        : activeUpstreamUrl
          ? { tone: 'neutral', label: '未测试' }
          : { tone: 'warn', label: '未配置' };

  const compilerStepState: 'passed' | 'failed' | 'optional' | 'untested' = compilerProbe
    ? compilerProbe.status
    : compilerConfigured
      ? 'untested'
      : 'optional';
  const compilerTag: { tone: StatusTone; label: string } =
    compilerProbe?.status === 'passed'
      ? { tone: 'ok', label: '探测通过' }
      : compilerProbe?.status === 'failed'
        ? { tone: 'error', label: '探测失败' }
        : compilerConfigured
          ? { tone: 'neutral', label: '未探测' }
          : { tone: 'local', label: '可选 · 仅本地无损' };

  const upstreamBusy = Boolean(upstreamBusyByProto[clientMeta.protocol]);

  return (
    <div
      data-testid="first-run-onboarding"
      className="babel-hairline-panel space-y-5 p-4 sm:p-6"
    >
      {/* Hero heading + client target switcher */}
      <div className="space-y-3">
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="space-y-1">
            <div className="flex flex-wrap items-center gap-2">
              <h2 className="m-0 text-lg font-semibold text-[var(--text-primary)]">连接你的 AI 客户端</h2>
              <StatusTag tone={ctx.isCustomPort ? 'info' : 'neutral'} label={ctx.topologyLabel} />
            </div>
            <p className="m-0 text-sm text-[var(--text-secondary)]">
              保持现有模型与登录方式不变，按步骤验证连通后即可开始减少重复上下文的 Token 消耗。
            </p>
          </div>
          <StatusTag
            tone={isOffline ? 'error' : 'ok'}
            label={isOffline ? 'Babel 服务已断开' : `代理监听 ${ctx.listenAddr}`}
          />
        </div>

        <div className="flex flex-wrap items-center gap-2" role="group" aria-label="选择要接入的客户端">
          {CLIENT_OPTIONS.map((opt) => {
            const active = selectedClient === opt.id;
            return (
              <button
                key={opt.id}
                type="button"
                aria-pressed={active}
                onClick={() => setSelectedClient(opt.id)}
                className={[
                  'inline-flex h-8 items-center gap-1.5 rounded-[4px] border px-3 text-xs font-medium transition-colors',
                  active
                    ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                    : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]',
                ].join(' ')}
              >
                {opt.icon}
                <span>{opt.label}</span>
              </button>
            );
          })}
        </div>
      </div>

      {/* Guided 3-Step Live Verification Stepper */}
      <ol
        data-testid="onboarding-verification-stepper"
        className="m-0 list-none divide-y divide-[var(--border-subtle)] rounded-[6px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0"
      >
        {/* Step 1: Upstream configuration & connectivity check */}
        <li
          data-testid="onboarding-step-upstream"
          data-step-status={upstreamStepState}
          className="space-y-2.5 p-3.5 sm:p-4"
        >
          <div className="flex flex-wrap items-start justify-between gap-2.5">
            <div className="flex min-w-0 flex-1 items-start gap-2.5">
              <span
                className={`mt-0.5 inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[4px] border font-mono text-xs font-semibold tabular-nums ${stepBadgeClasses(
                  activeUpstreamProbe?.status === 'passed'
                    ? 'passed'
                    : activeUpstreamProbe?.status === 'failed'
                      ? 'failed'
                      : activeUpstreamUrl
                        ? 'active'
                        : 'warn',
                )}`}
                aria-hidden="true"
              >
                {activeUpstreamProbe?.status === 'passed' ? <Check className="h-3.5 w-3.5" /> : '1'}
              </span>
              <div className="min-w-0 flex-1 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <h3 className="m-0 text-xs font-semibold text-[var(--text-primary)]">
                    上游服务配置与连通检查
                  </h3>
                  <StatusTag tone={upstreamTag.tone} label={upstreamTag.label} />
                </div>
                <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 font-mono text-xs text-[var(--text-muted)]">
                  <span className="text-[var(--text-secondary)]">{activeUpstreamLabel}</span>
                  <span className="truncate">
                    {activeUpstreamUrl || '尚未配置（需配置官方或中转站地址）'}
                  </span>
                </div>
              </div>
            </div>

            <div className="flex shrink-0 flex-wrap items-center gap-1.5">
              <Button
                size="sm"
                variant="secondary"
                disabled={isOffline || upstreamBusy}
                loading={upstreamBusy}
                onClick={() => void handleTestUpstream()}
              >
                <Globe className="h-3.5 w-3.5" aria-hidden="true" />
                <span>测试上游连通</span>
              </Button>
              {onNavigate && (
                <Button
                  size="sm"
                  variant={activeUpstreamUrl ? 'ghost' : 'secondary'}
                  onClick={() => onNavigate('settings')}
                >
                  <Settings className="h-3 w-3" aria-hidden="true" />
                  <span>{activeUpstreamUrl ? '修改' : '配置'}</span>
                </Button>
              )}
            </div>
          </div>

          {activeUpstreamProbe && (
            <div
              role="status"
              aria-live="polite"
              data-testid="onboarding-upstream-result"
              className={`rounded-[4px] border px-3 py-2 text-xs ${
                activeUpstreamProbe.status === 'passed'
                  ? 'border-[var(--status-ok-border,var(--status-ok))] bg-[var(--status-ok-tint)] text-[var(--status-ok)]'
                  : 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
              }`}
            >
              <div className="flex flex-wrap items-center justify-between gap-2 font-mono tabular-nums">
                <span className="font-sans font-medium">
                  {activeUpstreamProbe.error || activeUpstreamProbe.data?.detail || '上游检测完成'}
                </span>
                {activeUpstreamProbe.data && (
                  <span>
                    {activeUpstreamProbe.data.status_code !== undefined
                      ? `HTTP ${activeUpstreamProbe.data.status_code} · `
                      : ''}
                    {activeUpstreamProbe.data.latency_ms} ms
                  </span>
                )}
              </div>
              {activeUpstreamProbe.data?.hint && (
                <div className="mt-1 text-[var(--text-secondary)]">建议：{activeUpstreamProbe.data.hint}</div>
              )}
            </div>
          )}
        </li>

        {/* Step 2: Compiler model probe */}
        <li
          data-testid="onboarding-step-compiler"
          data-step-status={compilerStepState}
          className="space-y-2.5 p-3.5 sm:p-4"
        >
          <div className="flex flex-wrap items-start justify-between gap-2.5">
            <div className="flex min-w-0 flex-1 items-start gap-2.5">
              <span
                className={`mt-0.5 inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[4px] border font-mono text-xs font-semibold tabular-nums ${stepBadgeClasses(
                  compilerProbe?.status === 'passed'
                    ? 'passed'
                    : compilerProbe?.status === 'failed'
                      ? 'failed'
                      : compilerConfigured
                        ? 'active'
                        : 'optional',
                )}`}
                aria-hidden="true"
              >
                {compilerProbe?.status === 'passed' ? <Check className="h-3.5 w-3.5" /> : '2'}
              </span>
              <div className="min-w-0 flex-1 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <h3 className="m-0 text-xs font-semibold text-[var(--text-primary)]">
                    编译器模型探测
                  </h3>
                  <StatusTag tone={compilerTag.tone} label={compilerTag.label} />
                </div>
                <div className="truncate font-mono text-xs text-[var(--text-muted)]">
                  {compilerConfigured
                    ? `${compilerModelName || '已配置'}（支持语义压缩与智能改写）`
                    : '未配置编译模型仍可运行，默认执行 <1ms 本地无损压缩'}
                </div>
              </div>
            </div>

            <div className="flex shrink-0 flex-wrap items-center gap-1.5">
              <Button
                size="sm"
                variant={compilerConfigured ? 'secondary' : 'ghost'}
                disabled={isOffline || compilerBusy}
                loading={compilerBusy}
                onClick={() => void handleTestCompiler()}
              >
                <Cpu className="h-3.5 w-3.5" aria-hidden="true" />
                <span>探测编译器</span>
              </Button>
              {onNavigate && (
                <Button size="sm" variant="ghost" onClick={() => onNavigate('settings')}>
                  <Settings className="h-3 w-3" aria-hidden="true" />
                  <span>{compilerConfigured ? '修改' : '配置'}</span>
                </Button>
              )}
            </div>
          </div>

          {compilerProbe && (
            <div
              role="status"
              aria-live="polite"
              data-testid="onboarding-compiler-result"
              className={`rounded-[4px] border px-3 py-2 text-xs ${
                compilerProbe.status === 'passed'
                  ? 'border-[var(--status-ok-border,var(--status-ok))] bg-[var(--status-ok-tint)] text-[var(--status-ok)]'
                  : 'border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]'
              }`}
            >
              <div className="flex flex-wrap items-center justify-between gap-2 font-mono tabular-nums">
                <span className="font-sans font-medium">
                  {compilerProbe.error || compilerProbe.data?.detail || '编译器探测完成'}
                </span>
                {compilerProbe.data && (
                  <span>
                    {compilerProbe.data.model ? `${compilerProbe.data.model} · ` : ''}
                    {compilerProbe.data.latency_ms} ms
                  </span>
                )}
              </div>
              {compilerProbe.data?.hint && (
                <div className="mt-1 text-[var(--text-secondary)]">建议：{compilerProbe.data.hint}</div>
              )}
            </div>
          )}
        </li>

        {/* Step 3: Client setup recipe & live traffic listener */}
        <li
          data-testid="onboarding-step-traffic"
          data-step-status={isOffline ? 'offline' : 'listening'}
          className="space-y-3 p-3.5 sm:p-4"
        >
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div className="flex min-w-0 items-start gap-2.5">
              <span
                className={`mt-0.5 inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-[4px] border font-mono text-xs font-semibold tabular-nums ${stepBadgeClasses(
                  isOffline ? 'failed' : 'active',
                )}`}
                aria-hidden="true"
              >
                {isOffline ? <AlertCircle className="h-3.5 w-3.5" /> : '3'}
              </span>
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <h3 className="m-0 text-xs font-semibold text-[var(--text-primary)]">
                    客户端接入与实时流量监听
                  </h3>
                  <StatusTag
                    tone={isOffline ? 'error' : 'info'}
                    label={isOffline ? '监听离线' : '监听就绪'}
                  />
                </div>
                <div className="font-mono text-xs text-[var(--text-muted)]">
                  入口 {ctx.origin} · 诊断：{ctx.doctorCmd} --json
                </div>
              </div>
            </div>
          </div>

          <div className="space-y-2.5 pl-0 sm:pl-8">
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--border-strong)] bg-[var(--bg-surface)] px-3 py-2.5">
              <pre
                data-testid="first-run-command"
                className="m-0 min-w-0 flex-1 overflow-x-auto font-mono text-xs text-[var(--text-primary)]"
              >
                {primaryCommand}
              </pre>
              <Button
                size="sm"
                variant="primary"
                onClick={() => void handleCopy('primary', '启动命令', primaryCommand)}
              >
                {copiedKey === 'primary' ? (
                  <>
                    <Check className="h-3.5 w-3.5" aria-hidden="true" />
                    <span>已复制</span>
                  </>
                ) : (
                  <>
                    <Copy className="h-3.5 w-3.5" aria-hidden="true" />
                    <span>复制</span>
                  </>
                )}
              </Button>
            </div>

            <div className="break-all font-mono text-xs text-[var(--text-muted)]">{secondaryEnvHint}</div>

            <div className="flex flex-wrap items-center gap-2 pt-0.5">
              <Button
                size="sm"
                variant={showAiPrompt ? 'primary' : 'secondary'}
                aria-expanded={showAiPrompt}
                onClick={() => setShowAiPrompt((v) => !v)}
              >
                <Bot className="h-3.5 w-3.5" aria-hidden="true" />
                <span>发给 AI 帮我配</span>
              </Button>
              <Button
                size="sm"
                variant={showDiagnostics ? 'primary' : 'secondary'}
                aria-expanded={showDiagnostics}
                disabled={isOffline}
                onClick={() => setShowDiagnostics((v) => !v)}
              >
                <Stethoscope className="h-3.5 w-3.5" aria-hidden="true" />
                <span>检查连接</span>
              </Button>
              <Button
                size="sm"
                variant="ghost"
                aria-expanded={showFullGuide}
                onClick={() => setShowFullGuide((v) => !v)}
              >
                <span>{showFullGuide ? '收起完整接入矩阵' : '查看 LAN / 全部接入方式'}</span>
              </Button>
            </div>

            {showAiPrompt && (
              <div className="space-y-2 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-[var(--text-secondary)]">
                    复制下方提示词发给你的 AI 助手（含当前实例端口与验证步骤）
                  </span>
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={() => void handleCopy('ai-prompt', 'AI 配置提示词', aiPrompt)}
                  >
                    {copiedKey === 'ai-prompt' ? '已复制' : '复制提示词'}
                  </Button>
                </div>
                <pre className="m-0 overflow-x-auto whitespace-pre-wrap font-mono text-xs leading-relaxed text-[var(--text-primary)]">
                  {aiPrompt}
                </pre>
              </div>
            )}

            {showDiagnostics && (
              <ProxyDiagnosticsPanel
                defaultProtocol={clientMeta.protocol}
                onCompleted={onTrafficProbeDone}
              />
            )}

            {showFullGuide && (
              <div className="pt-1">
                <ClientOnboardingPanel health={health} setup={setup} />
              </div>
            )}

            {/* Live traffic readiness indicator */}
            <div
              data-testid="onboarding-traffic-readiness"
              className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--border-subtle)] bg-[var(--bg-surface)] px-3 py-2 text-xs text-[var(--text-muted)]"
            >
              <div className="flex items-center gap-2">
                <span
                  className={`h-2 w-2 shrink-0 rounded-[1.5px] ${
                    isOffline ? 'bg-[var(--status-error)]' : 'bg-[var(--accent-cyan)] animate-pulse'
                  }`}
                  aria-hidden="true"
                />
                <span>
                  {isOffline
                    ? '服务已断开，重连后将自动监听首条客户端请求。'
                    : '等待第一条客户端请求……收到流量后将自动切换为实时运行控制台。'}
                </span>
              </div>
              <span className="font-mono text-xs text-[var(--text-faint)]">
                首次出现的内容会先原文透传并在后台预热
              </span>
            </div>
          </div>
        </li>
      </ol>
    </div>
  );
}
