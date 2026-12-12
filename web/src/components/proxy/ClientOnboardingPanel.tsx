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
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';
import Tabs, { type TabItem } from '../ui/Tabs';
import { useToast } from '../ui/ToastProvider';
import { copyToClipboard, resolveProxyHost, resolveProxyOrigin } from './formatters';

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

type AiClientTarget = 'claude' | 'codex' | 'gemini' | 'desktop' | 'sdk';

const AI_TARGET_OPTIONS: Array<{ id: AiClientTarget; label: string }> = [
  { id: 'claude', label: 'Claude Code' },
  { id: 'codex', label: 'Codex CLI' },
  { id: 'gemini', label: 'Gemini CLI' },
  { id: 'desktop', label: 'Cline / Cherry Studio' },
  { id: 'sdk', label: 'OpenAI SDK' },
];

export default function ClientOnboardingPanel({ health, setup }: ClientOnboardingPanelProps) {
  const { pushToast } = useToast();
  const [activeTab, setActiveTab] = useState<OnboardingTabId>('claude');
  const [collapsed, setCollapsed] = useState(false);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [aiTarget, setAiTarget] = useState<AiClientTarget>('claude');
  const copyTimerRef = useRef<number | null>(null);

  const origin = resolveProxyOrigin();
  const host = resolveProxyHost();
  const openaiBase = `${origin}/v1`;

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

  const upstreamAnthropic = setup?.upstream_anthropic || health?.profile?.upstream_anthropic || '';
  const upstreamOpenAI = setup?.upstream_openai || health?.profile?.upstream_openai || '';
  const upstreamGemini = setup?.upstream_gemini || health?.profile?.upstream_gemini || '';
  const lanUrls = health?.listen?.lan_urls ?? [];

  const snippets = useMemo(() => {
    return {
      claudeWrap: 'babel wrap -- claude',
      claudeEnv: `export ANTHROPIC_BASE_URL="${origin}"`,
      codexWrap: 'babel wrap -- codex',
      codexEnv: `export OPENAI_BASE_URL="${openaiBase}"`,
      geminiWrap: 'babel wrap -- gemini',
      geminiEnv: `export GOOGLE_GEMINI_BASE_URL="${origin}"`,
      desktopOpenAI: openaiBase,
      desktopAnthropic: origin,
      desktopCors: `BABEL_PROXY_ALLOWED_ORIGINS="${origin}" babel -serve ${host}`,
      sdkPython: `from openai import OpenAI\n\nclient = OpenAI(\n    base_url="${openaiBase}",\n    api_key="<你的上游 API Key>",\n)`,
      sdkNode: `import OpenAI from "openai";\n\nconst client = new OpenAI({\n  baseURL: "${openaiBase}",\n  apiKey: process.env.OPENAI_API_KEY,\n});`,
      lanStart: `babel -lan -serve 0.0.0.0:18080`,
      lanAuth: `export BABEL_ALLOWED_HOSTS="${host}"\nexport BABEL_AUTH_TOKEN="<管理接口口令>"\nbabel -serve 0.0.0.0:18080`,
    };
  }, [host, openaiBase, origin]);

  const aiPromptText = useMemo(() => {
    const clientLineMap: Record<AiClientTarget, string> = {
      claude: `目标客户端：Claude Code。请设置环境变量 ANTHROPIC_BASE_URL="${origin}"，或直接通过 \`babel wrap -- claude\` 启动（wrap 会在检测到 ${origin} 健康运行时自动复用该实例）。若尚未配置 Anthropic 上游，请执行 \`cd ~ && babel -profile main -upstream-anthropic https://api.anthropic.com -save-config\`（中转站请替换为对应地址）。`,
      codex: `目标客户端：Codex CLI。请设置环境变量 OPENAI_BASE_URL="${openaiBase}"，或直接通过 \`babel wrap -- codex\` 启动。务必确保已设置 \`-upstream-openai\`（官方为 https://api.openai.com/v1，或你的中转站地址）。`,
      gemini: `目标客户端：Gemini CLI。请设置环境变量 GOOGLE_GEMINI_BASE_URL="${origin}"，或通过 \`babel wrap -- gemini\` 启动。若尚未配置 Gemini 上游，请执行 \`cd ~ && babel -profile main -upstream-gemini https://generativelanguage.googleapis.com -save-config\`。`,
      desktop: `目标客户端：Cline / Cherry Studio。请在客户端配置中保持原 API Key 与模型名不变，将 Base URL 设为 ${openaiBase}（OpenAI 协议）或 ${origin}（Anthropic 协议）。若客户端携带 Origin 触发 CORS 拦截，请携带 BABEL_PROXY_ALLOWED_ORIGINS="<客户端Origin>" 启动 Babel。`,
      sdk: `目标客户端：OpenAI SDK（Python / Node.js）。保持原有 api_key 与 model 不变，将 base_url / baseURL 改为 "${openaiBase}"，并确认 Babel 已配置 -upstream-openai。`,
    };

    return [
      '请帮我把本地/远端客户端接入已运行的 Babel Compiler 透明代理，不要改动 API Key 或模型名，也不要手改 ~/.babel_config.json。',
      '',
      `1. 当前代理入口：${origin}（OpenAI 兼容路径：${openaiBase}）`,
      `2. ${clientLineMap[aiTarget]}`,
      '3. 验证步骤：',
      '   a) 运行 `babel doctor -json`，确认 proxy=pass 且对应协议的 upstreams.detail 显示「显式配置」。',
      `   b) 在客户端发送一条测试消息后运行 \`curl -s ${origin}/healthz\`，确认 metrics.requests_total 增长。`,
      `   c) 打开 ${origin} →「透明代理」核对日志与决策状态。`,
    ].join('\n');
  }, [aiTarget, openaiBase, origin]);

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
    <section
      aria-label="60秒接入指南"
      className="babel-hairline-panel overflow-hidden"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-4 py-2.5">
        <div className="flex flex-wrap items-center gap-2.5">
          <Globe className="h-4 w-4 text-[var(--accent-cyan)]" aria-hidden="true" />
          <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">60秒接入指南</h2>
          <span className="font-mono text-xs text-[var(--text-muted)] tabular-nums">
            当前入口 {origin}
          </span>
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
                    保持客户端自带登录态或 API Key 不变，仅将 Anthropic 请求基址指向 Babel；
                    <code className="mx-1 rounded-[4px] bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-xs text-[var(--text-primary)]">
                      babel wrap
                    </code>
                    会在检测到 <code className="font-mono">127.0.0.1:8080</code> 健康运行时自动复用现有实例。
                  </p>
                  <StatusTag
                    tone={upstreamAnthropic ? 'ok' : 'warn'}
                    label={upstreamAnthropic ? `上游 ${upstreamAnthropic}` : '待配置 -upstream-anthropic'}
                  />
                </div>
                <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                  {renderCopySnippet(
                    'claude-wrap',
                    '单次会话启动（推荐）',
                    snippets.claudeWrap,
                    '自动注入环境变量；若 127.0.0.1:8080 已健康运行则直接复用，不会重复拉起服务。',
                  )}
                  {renderCopySnippet(
                    'claude-env',
                    '环境变量直连（反代/自定义端口保持一致）',
                    snippets.claudeEnv,
                    'Windows PowerShell：$env:ANTHROPIC_BASE_URL="' + origin + '"',
                  )}
                </div>
              </>
            )}

            {activeTab === 'codex' && (
              <>
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <p className="m-0 text-[var(--text-secondary)]">
                    Codex CLI 使用 OpenAI 协议（需带 <code className="font-mono">/v1</code> 后缀）。务必通过
                    <code className="mx-1 font-mono">-upstream-openai</code> 显式指定上游，避免回退到编译器地址。
                  </p>
                  <StatusTag
                    tone={upstreamOpenAI ? 'ok' : 'warn'}
                    label={upstreamOpenAI ? `上游 ${upstreamOpenAI}` : '待配置 -upstream-openai'}
                  />
                </div>
                <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
                  {renderCopySnippet(
                    'codex-wrap',
                    '单次会话启动（自动复用运行中实例）',
                    snippets.codexWrap,
                    '当 127.0.0.1:8080 处于健康状态时，wrap 自动复用当前守护代理。',
                  )}
                  {renderCopySnippet('codex-env', '环境变量直连', snippets.codexEnv)}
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
                  {renderCopySnippet('gemini-wrap', '单次会话启动', snippets.geminiWrap)}
                  {renderCopySnippet('gemini-env', '环境变量直连', snippets.geminiEnv)}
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
                  {lanUrls.length > 0 && (
                    <StatusTag tone="info" label={`LAN ${lanUrls[0]}`} />
                  )}
                </div>
                <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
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
                </div>
              </>
            )}

            {activeTab === 'ai-prompt' && (
              <div className="space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs text-[var(--text-secondary)]">
                    选择要接入的客户端，生成含精确端点与验证命令的提示词发给 AI 助手：
                  </span>
                  <div className="inline-flex flex-wrap items-center gap-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5">
                    {AI_TARGET_OPTIONS.map((opt) => {
                      const active = aiTarget === opt.id;
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          onClick={() => setAiTarget(opt.id)}
                          aria-pressed={active}
                          className={[
                            'rounded-[4px] px-2 py-1 text-xs font-medium transition-colors',
                            active
                              ? 'bg-[var(--bg-surface-2)] text-[var(--text-primary)] border border-[var(--border-hairline)]'
                              : 'text-[var(--text-muted)] hover:text-[var(--text-primary)] border border-transparent',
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
