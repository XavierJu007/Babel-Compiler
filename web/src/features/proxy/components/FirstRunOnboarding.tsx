import { useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertCircle,
  Bot,
  Check,
  CheckCircle2,
  Circle,
  Code2,
  Copy,
  Laptop,
  Settings,
  Sparkles,
  Stethoscope,
  Terminal,
} from 'lucide-react';
import type { HealthResponse, ProxyProtocolId, ProxySetupInfo } from '../../../api/types';
import ClientOnboardingPanel from '../../../components/proxy/ClientOnboardingPanel';
import { copyToClipboard } from '../../../components/proxy/formatters';
import Button from '../../../components/ui/Button';
import StatusTag from '../../../components/ui/StatusTag';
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

export default function FirstRunOnboarding({
  health,
  setup,
  onNavigate,
  onTrafficProbeDone,
}: FirstRunOnboardingProps) {
  const { pushToast } = useToast();
  const { isOffline, compiler } = useRuntime();
  const [selectedClient, setSelectedClient] = useState<AiClientTarget>('claude');
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [showAiPrompt, setShowAiPrompt] = useState(false);
  const [showDiagnostics, setShowDiagnostics] = useState(false);
  const [showFullGuide, setShowFullGuide] = useState(false);
  const copyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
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

  const compilerConfigured =
    compiler === 'ready' ||
    Boolean(setup?.compiler_profile?.configured ?? health?.compiler_profile?.configured ?? health?.profile?.model);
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

  return (
    <div
      data-testid="first-run-onboarding"
      className="babel-hairline-panel space-y-5 p-4 sm:p-6"
    >
      {/* Hero heading */}
      <div className="space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="m-0 text-lg font-semibold text-[var(--text-primary)]">连接你的 AI 客户端</h2>
          <StatusTag tone={ctx.isCustomPort ? 'info' : 'neutral'} label={ctx.topologyLabel} />
        </div>
        <p className="m-0 text-sm text-[var(--text-secondary)]">
          保持现有模型与登录方式不变，开始减少重复上下文的 Token 消耗。
        </p>
      </div>

      {/* Step 01: Select Client */}
      <div className="space-y-2">
        <div className="flex items-center gap-2 text-xs font-semibold text-[var(--text-primary)]">
          <span className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] bg-[var(--accent-tint)] font-mono text-[var(--accent-cyan)]">
            01
          </span>
          <span>选择客户端</span>
        </div>
        <div className="flex flex-wrap gap-2" role="group" aria-label="选择要接入的客户端">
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

      {/* Step 02: Verify Connection */}
      <div className="space-y-2">
        <div className="flex items-center gap-2 text-xs font-semibold text-[var(--text-primary)]">
          <span className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] bg-[var(--accent-tint)] font-mono text-[var(--accent-cyan)]">
            02
          </span>
          <span>确认连接</span>
        </div>

        <div className="divide-y divide-[var(--border-subtle)] rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] text-xs">
          {/* Row 1: Babel Proxy */}
          <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2.5">
            <div className="flex min-w-0 items-center gap-2">
              {isOffline ? (
                <AlertCircle className="h-4 w-4 shrink-0 text-[var(--status-error)]" aria-hidden="true" />
              ) : (
                <CheckCircle2 className="h-4 w-4 shrink-0 text-[var(--status-ok)]" aria-hidden="true" />
              )}
              <span className="font-medium text-[var(--text-primary)]">Babel 代理</span>
              <span className="truncate font-mono text-[var(--text-secondary)]">
                {ctx.listenAddr}
                {ctx.origin !== `http://${ctx.listenAddr}` ? ` (${ctx.origin})` : ''}
              </span>
            </div>
            <StatusTag
              tone={isOffline ? 'error' : 'ok'}
              label={isOffline ? '服务已断开' : '监听就绪'}
            />
          </div>

          {/* Row 2: Upstream */}
          <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2.5">
            <div className="flex min-w-0 items-center gap-2">
              {activeUpstreamUrl ? (
                <CheckCircle2 className="h-4 w-4 shrink-0 text-[var(--status-ok)]" aria-hidden="true" />
              ) : (
                <AlertCircle className="h-4 w-4 shrink-0 text-[var(--status-warn)]" aria-hidden="true" />
              )}
              <span className="font-medium text-[var(--text-primary)]">{activeUpstreamLabel}</span>
              <span className="truncate font-mono text-[var(--text-muted)]">
                {activeUpstreamUrl || '尚未配置（需配置官方或中转站地址）'}
              </span>
            </div>
            {onNavigate && (
              <Button size="sm" variant={activeUpstreamUrl ? 'ghost' : 'secondary'} onClick={() => onNavigate('settings')}>
                <Settings className="h-3 w-3" aria-hidden="true" />
                <span>{activeUpstreamUrl ? '修改' : '配置'}</span>
              </Button>
            )}
          </div>

          {/* Row 3: Compiler Model */}
          <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2.5">
            <div className="flex min-w-0 items-center gap-2">
              {compilerConfigured ? (
                <CheckCircle2 className="h-4 w-4 shrink-0 text-[var(--status-ok)]" aria-hidden="true" />
              ) : (
                <Circle className="h-4 w-4 shrink-0 text-[var(--text-muted)]" aria-hidden="true" />
              )}
              <span className="font-medium text-[var(--text-primary)]">编译模型</span>
              <span className="truncate font-mono text-[var(--text-muted)]">
                {compilerConfigured
                  ? `${compilerModelName || '已配置'}（支持语义压缩）`
                  : '可选，当前仅使用 <1ms 本地无损压缩'}
              </span>
            </div>
            {onNavigate && (
              <Button size="sm" variant="ghost" onClick={() => onNavigate('settings')}>
                <span>配置</span>
              </Button>
            )}
          </div>
        </div>
      </div>

      {/* Step 03: Launch Client */}
      <div className="space-y-2.5">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2 text-xs font-semibold text-[var(--text-primary)]">
            <span className="inline-flex h-5 w-5 items-center justify-center rounded-[4px] bg-[var(--accent-tint)] font-mono text-[var(--accent-cyan)]">
              03
            </span>
            <span>启动客户端</span>
          </div>
          <span className="font-mono text-xs text-[var(--text-muted)]">诊断：{ctx.doctorCmd} --json</span>
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2 rounded-[4px] border border-[var(--border-strong)] bg-[var(--bg-inset)] px-3 py-2.5">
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

        <div className="font-mono text-xs text-[var(--text-muted)] break-all">{secondaryEnvHint}</div>

        <div className="flex flex-wrap items-center gap-2 pt-1">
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
          <div className="space-y-2 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-3">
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
          <div className="pt-2">
            <ClientOnboardingPanel health={health} setup={setup} />
          </div>
        )}
      </div>

      {/* Waiting for first request footer */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-[var(--border-subtle)] pt-3 text-xs text-[var(--text-muted)]">
        <div className="flex items-center gap-2">
          <span
            className={`h-2 w-2 rounded-[1.5px] ${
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
  );
}
