import { useEffect, useMemo, useRef, useState } from 'react';
import {
  Bot,
  Check,
  ChevronDown,
  ChevronUp,
  Code2,
  Copy,
  Globe,
  Laptop,
  Shield,
  Sparkles,
  Terminal,
} from 'lucide-react';
import type { HealthResponse, ProxySetupInfo } from '../../api/types';
import {
  buildAiSetupPrompt,
  resolveInstanceContext,
  type AiClientTarget,
} from '../../shared/formatting/instance';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';
import Tabs, { type TabItem } from '../ui/Tabs';
import { useToast } from '../ui/ToastProvider';
import { copyToClipboard } from './formatters';

export type OnboardingTabId =
  | 'claude'
  | 'codex'
  | 'gemini'
  | 'desktop'
  | 'sdk'
  | 'lan'
  | 'ai-prompt';

export interface ClientOnboardingPanelProps {
  health: HealthResponse | null;
  setup?: ProxySetupInfo | null;
  defaultCollapsed?: boolean;
  initialTab?: OnboardingTabId;
}

const ONBOARDING_TABS: TabItem<OnboardingTabId>[] = [
  { id: 'claude', label: 'Claude Code', icon: <Terminal className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'codex', label: 'Codex CLI', icon: <Terminal className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'gemini', label: 'Gemini CLI', icon: <Sparkles className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'desktop', label: 'Cline / Cherry Studio', icon: <Laptop className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'sdk', label: 'OpenAI SDK', icon: <Code2 className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'lan', label: 'LAN / 远程 / 鉴权', icon: <Shield className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'ai-prompt', label: '发给 AI 帮我配', icon: <Bot className="h-3.5 w-3.5" aria-hidden="true" /> },
];

const AI_TARGET_OPTIONS: Array<{ id: AiClientTarget; label: string }> = [
  { id: 'claude', label: 'Claude Code' },
  { id: 'codex', label: 'Codex CLI' },
  { id: 'gemini', label: 'Gemini CLI' },
  { id: 'desktop', label: 'Cline / Cherry Studio' },
  { id: 'sdk', label: 'OpenAI SDK' },
];

export default function ClientOnboardingPanel({
  health,
  setup,
  defaultCollapsed = false,
  initialTab = 'claude',
}: ClientOnboardingPanelProps) {
  const { pushToast } = useToast();
  const [activeTab, setActiveTab] = useState<OnboardingTabId>(initialTab);
  const [collapsed, setCollapsed] = useState(defaultCollapsed);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [aiTarget, setAiTarget] = useState<AiClientTarget>('claude');
  const copyTimerRef = useRef<number | null>(null);

  const ctx = useMemo(() => resolveInstanceContext(health), [health]);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const handleCopy = async (id: string, label: string, text: string) => {
    const ok = await copyToClipboard(text);
    if (!ok) {
      pushToast({ title: `复制「${label}」失败`, description: '请检查剪贴板权限或手动选中复制。', tone: 'error' });
      return;
    }
    setCopiedId(id);
    pushToast({ title: `已复制：${label}`, tone: 'ok' });
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
    }
    copyTimerRef.current = window.setTimeout(() => {
      setCopiedId((prev) => (prev === id ? null : prev));
    }, 1800);
  };

  const upstreamAnthropic =
    setup?.upstream_profile?.anthropic_url ||
    setup?.upstream_anthropic ||
    health?.upstream_profile?.anthropic_url ||
    health?.profile?.upstream_anthropic ||
    '';
  const upstreamOpenAI =
    setup?.upstream_profile?.openai_url ||
    setup?.upstream_openai ||
    health?.upstream_profile?.openai_url ||
    health?.profile?.upstream_openai ||
    '';
  const upstreamGemini =
    setup?.upstream_profile?.gemini_url ||
    setup?.upstream_gemini ||
    health?.upstream_profile?.gemini_url ||
    health?.profile?.upstream_gemini ||
    '';

  const snippets = useMemo(() => {
    return {
      claudeWrap: ctx.claudeWrapCmd,
      claudeEnv: ctx.claudeEnvCmd,
      codexWrap: ctx.codexWrapCmd,
      codexEnv: ctx.codexEnvCmd,
      geminiWrap: ctx.geminiWrapCmd,
      geminiEnv: ctx.geminiEnvCmd,
      doctor: `${ctx.doctorCmd} --json`,
      desktopOpenAI: ctx.openaiBase,
      desktopAnthropic: ctx.origin,
      desktopCors: ctx.corsRestartCmd,
      sdkPython: `from openai import OpenAI\n\nclient = OpenAI(\n    base_url="${ctx.openaiBase}",\n    api_key="<你的上游 API Key>",\n)`,
      sdkNode: `import OpenAI from "openai";\n\nconst client = new OpenAI({\n  baseURL: "${ctx.openaiBase}",\n  apiKey: process.env.OPENAI_API_KEY,\n});`,
      lanStart: `babel serve --lan 0.0.0.0:18080`,
      lanAuth: `export BABEL_ALLOWED_HOSTS="${ctx.host}"\nexport BABEL_AUTH_TOKEN="<管理接口口令>"\nbabel serve 0.0.0.0:18080`,
    };
  }, [ctx]);

  const aiPromptText = useMemo(() => buildAiSetupPrompt(aiTarget, ctx), [aiTarget, ctx]);

  const wrapHint =
    ctx.topology === 'reverse_proxy'
      ? `反向代理远端客户端请使用右侧环境变量直连；仅在 Babel 所在主机运行时使用 ${ctx.wrapPrefix}。`
      : ctx.isCustomPort
        ? `当前实例运行在自定义端口 ${ctx.listenAddr}，已自动附加 --serve 以确保直连当前实例。`
        : `自动注入环境变量；检测到 ${ctx.listenAddr} 健康运行时直接复用，也可用 ${ctx.installPrefix} 一键可逆接入。`;

  const renderCopySnippet = (id: string, label: string, code: string, hint?: string) => {
    const copied = copiedId === id;
    return (
      <div className="border-t border-[var(--border-hairline)] bg-[var(--bg-inset)]">
        <div className="flex items-center justify-between border-b border-[var(--border-subtle)] px-3 py-1.5">
          <span className="font-mono text-xs text-[var(--text-muted)]">{label}</span>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => void handleCopy(id, label, code)}
            aria-label={`复制 ${label}`}
            className="h-6 px-2 text-xs"
          >
            {copied ? (
              <>
                <Check className="h-3 w-3 text-[var(--status-ok)]" aria-hidden="true" />
                <span className="text-[var(--status-ok)]">已复制</span>
              </>
            ) : (
              <>
                <Copy className="h-3 w-3" aria-hidden="true" />
                <span>复制</span>
              </>
            )}
          </Button>
        </div>
        <pre className="m-0 overflow-x-auto px-3 py-2.5 font-mono text-xs leading-relaxed text-[var(--text-primary)]">
          {code}
        </pre>
        {hint && (
          <div className="border-t border-[var(--border-subtle)] px-3 py-1.5 text-xs text-[var(--text-muted)]">
            {hint}
          </div>
        )}
      </div>
    );
  };

  return (
    <section aria-label="60秒接入指南" className="babel-hairline-panel overflow-hidden">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex flex-wrap items-center gap-2.5">
          <Globe className="h-4 w-4 text-[var(--accent-cyan)]" aria-hidden="true" />
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">60秒接入指南</h2>
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            当前入口 {ctx.origin}
          </span>
          <StatusTag tone={ctx.isCustomPort ? 'info' : 'neutral'} label={ctx.topologyLabel} />
        </div>
        <Button
          size="sm"
          variant="ghost"
          onClick={() => setCollapsed((v) => !v)}
          aria-expanded={!collapsed}
        >
          {collapsed ? (
            <>
              <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
              <span>展开指南</span>
            </>
          ) : (
            <>
              <ChevronUp className="h-3.5 w-3.5" aria-hidden="true" />
              <span>收起</span>
            </>
          )}
        </Button>
      </div>

      {!collapsed && (
        <div>
          <div className="overflow-x-auto bg-[var(--bg-surface)] px-3 pt-1">
            <Tabs
              items={ONBOARDING_TABS}
              activeId={activeTab}
              onChange={setActiveTab}
              ariaLabel="客户端接入方式"
              layoutId="proxy-onboarding-tab"
            />
          </div>

          <div
            id={`panel-${activeTab}`}
            role="tabpanel"
            aria-labelledby={`tab-${activeTab}`}
            className="space-y-3 p-4"
          >
            {activeTab === 'claude' && (
              <>
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <p className="m-0 text-[var(--text-secondary)]">
                    保持客户端自带登录态或 API Key 不变，仅将 Anthropic 请求基址指向当前实例{' '}
                    <code className="rounded-[4px] bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[var(--text-primary)]">
                      {ctx.origin}
                    </code>
                    。
                  </p>
                  <StatusTag
                    tone={upstreamAnthropic ? 'ok' : 'warn'}
                    label={upstreamAnthropic ? `上游 ${upstreamAnthropic}` : '待配置 -upstream-anthropic'}
                  />
                </div>
                <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                  {renderCopySnippet(
                    'claude-wrap',
                    ctx.topology === 'reverse_proxy' ? '本机启动（在 Babel 主机执行）' : '单次会话启动（推荐）',
                    snippets.claudeWrap,
                    wrapHint,
                  )}
                  {renderCopySnippet(
                    'claude-env',
                    '环境变量直连（反代/自定义端口保持一致）',
                    snippets.claudeEnv,
                    `Windows PowerShell：${ctx.claudePowerShellCmd} · 诊断：${snippets.doctor}`,
                  )}
                </div>
              </>
            )}

            {activeTab === 'codex' && (
              <>
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <p className="m-0 text-[var(--text-secondary)]">
                    Codex CLI 使用 OpenAI 协议（需带 <code className="font-mono">/v1</code> 后缀）。务必通过{' '}
                    <code className="font-mono">-upstream-openai</code> 显式指定上游，Babel 不会把未配置的上游静默转发给编译模型。
                  </p>
                  <StatusTag
                    tone={upstreamOpenAI ? 'ok' : 'warn'}
                    label={upstreamOpenAI ? `上游 ${upstreamOpenAI}` : '待配置 -upstream-openai'}
                  />
                </div>
                <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                  {renderCopySnippet('codex-wrap', '单次会话启动', snippets.codexWrap, wrapHint)}
                  {renderCopySnippet(
                    'codex-env',
                    '环境变量直连',
                    snippets.codexEnv,
                    `Windows PowerShell：${ctx.codexPowerShellCmd} · 诊断：${snippets.doctor}`,
                  )}
                </div>
              </>
            )}

            {activeTab === 'gemini' && (
              <>
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <p className="m-0 text-[var(--text-secondary)]">
                    Gemini CLI 通过 <code className="font-mono">GOOGLE_GEMINI_BASE_URL</code> 接入{' '}
                    <code className="font-mono">/v1beta/*</code> 透明代理通道。
                  </p>
                  <StatusTag
                    tone={upstreamGemini ? 'ok' : 'warn'}
                    label={upstreamGemini ? `上游 ${upstreamGemini}` : '待配置 -upstream-gemini'}
                  />
                </div>
                <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                  {renderCopySnippet('gemini-wrap', '单次会话启动', snippets.geminiWrap, wrapHint)}
                  {renderCopySnippet(
                    'gemini-env',
                    '环境变量直连',
                    snippets.geminiEnv,
                    `Windows PowerShell：${ctx.geminiPowerShellCmd} · 诊断：${snippets.doctor}`,
                  )}
                </div>
              </>
            )}

            {activeTab === 'desktop' && (
              <>
                <p className="m-0 text-xs text-[var(--text-secondary)]">
                  在 Cline、Cherry Studio 等桌面客户端的模型配置中，<strong>API Key 与模型名保持不变</strong>，仅替换 Base URL。
                  （提示：Cursor 的自定义 Base URL 请求经由其云端发出，无法直达本地 127.0.0.1。）
                </p>
                <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
                  {renderCopySnippet('desktop-openai', 'OpenAI 兼容 Base URL', snippets.desktopOpenAI)}
                  {renderCopySnippet('desktop-anth', 'Anthropic 协议 Base URL', snippets.desktopAnthropic)}
                  {renderCopySnippet(
                    'desktop-cors',
                    '如遇 CORS / Origin 拦截',
                    snippets.desktopCors,
                    '将 BABEL_PROXY_ALLOWED_ORIGINS 设为客户端实际 Origin 后重启 Babel。',
                  )}
                </div>
              </>
            )}

            {activeTab === 'sdk' && (
              <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                {renderCopySnippet('sdk-python', 'Python (OpenAI SDK)', snippets.sdkPython)}
                {renderCopySnippet('sdk-node', 'Node.js / TypeScript (OpenAI SDK)', snippets.sdkNode)}
              </div>
            )}

            {activeTab === 'lan' && (
              <>
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <p className="m-0 text-[var(--text-secondary)]">
                    默认仅监听回环地址；需要局域网 / 无桌面 Linux 远程访问时启用{' '}
                    <code className="font-mono">-lan</code> 或 <code className="font-mono">0.0.0.0:18080</code>。
                    <code className="mx-1 font-mono">BABEL_AUTH_TOKEN</code> 仅保护{' '}
                    <code className="font-mono">/api/*</code> 管理接口，<strong>不影响</strong>{' '}
                    <code className="font-mono">/v1/*</code> 与 <code className="font-mono">/v1beta/*</code> 代理转发流量。
                  </p>
                  {ctx.lanUrls.length > 0 && <StatusTag tone="info" label={`LAN ${ctx.lanUrls[0]}`} />}
                </div>
                <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
                  {renderCopySnippet(
                    'lan-start',
                    '局域网 / 无桌面终端监听',
                    snippets.lanStart,
                    '启动后打印可访问的 http://<LAN-IP>:18080 地址，不自动打开本地浏览器。',
                  )}
                  {renderCopySnippet(
                    'lan-auth',
                    '反向代理 Host 白名单与管理接口鉴权',
                    snippets.lanAuth,
                    '支持 Authorization: Bearer 或 X-Babel-Auth-Token 头部；代理流量 /v1/* 免此口令。',
                  )}
                  {renderCopySnippet(
                    'lan-doctor',
                    '当前实例健康诊断命令',
                    snippets.doctor,
                    '确保诊断指向当前监听端口，检查 proxy 与 upstreams.detail。',
                  )}
                </div>
              </>
            )}

            {activeTab === 'ai-prompt' && (
              <div className="space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs text-[var(--text-secondary)]">
                    选择要接入的客户端，生成含精确实例地址与诊断命令的提示词发给 AI 助手：
                  </span>
                  <div className="inline-flex flex-wrap items-center gap-1">
                    {AI_TARGET_OPTIONS.map((opt) => {
                      const active = aiTarget === opt.id;
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          onClick={() => setAiTarget(opt.id)}
                          aria-pressed={active}
                          className={[
                            'rounded-[4px] border px-2 py-1 text-xs font-medium transition-colors',
                            active
                              ? 'border-[var(--accent-primary)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                              : 'border-[var(--border-hairline)] bg-[var(--bg-inset)] text-[var(--text-muted)] hover:text-[var(--text-primary)]',
                          ].join(' ')}
                        >
                          {opt.label}
                        </button>
                      );
                    })}
                  </div>
                </div>
                {renderCopySnippet('ai-prompt-body', '可直接发送的配置提示词', aiPromptText)}
              </div>
            )}
          </div>
        </div>
      )}
    </section>
  );
}
