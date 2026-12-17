import type { HealthResponse } from '../../api/types';

export type AccessTopology = 'local_default' | 'local_custom_port' | 'lan_remote' | 'reverse_proxy';

export interface InstanceOnboardingContext {
  origin: string;
  openaiBase: string;
  host: string;
  listenAddr: string;
  port: number | null;
  isLoopback: boolean;
  isHttps: boolean;
  isCustomPort: boolean;
  topology: AccessTopology;
  topologyLabel: string;
  wrapPrefix: string;
  doctorCmd: string;
  installPrefix: string;
  lanUrls: string[];
  claudeInstallCmd: string;
  codexInstallCmd: string;
  geminiInstallCmd: string;
  claudeWrapCmd: string;
  codexWrapCmd: string;
  geminiWrapCmd: string;
  claudeEnvCmd: string;
  codexEnvCmd: string;
  geminiEnvCmd: string;
  claudePowerShellCmd: string;
  codexPowerShellCmd: string;
  geminiPowerShellCmd: string;
  healthCurlCmd: string;
  corsRestartCmd: string;
}

function isLoopbackHostname(hostname: string): boolean {
  const h = hostname.trim().toLowerCase();
  return h === '127.0.0.1' || h === 'localhost' || h === '::1' || h === '[::1]';
}

function parsePortNumber(raw: number | string | null | undefined): number | null {
  if (typeof raw === 'number') {
    return Number.isFinite(raw) && raw > 0 ? Math.trunc(raw) : null;
  }
  if (typeof raw === 'string') {
    const trimmed = raw.trim();
    if (!trimmed) return null;
    const parsed = Number(trimmed);
    return Number.isFinite(parsed) && parsed > 0 ? Math.trunc(parsed) : null;
  }
  return null;
}

function extractHostPort(hostStr: string): { hostname: string; port: number | null } {
  const trimmed = hostStr.trim();
  if (!trimmed) return { hostname: '127.0.0.1', port: 8080 };
  try {
    const parsed = new URL(trimmed.includes('://') ? trimmed : `http://${trimmed}`);
    const portNum = parsed.port ? Number(parsed.port) : null;
    return {
      hostname: parsed.hostname || '127.0.0.1',
      port: Number.isFinite(portNum) && portNum ? portNum : null,
    };
  } catch {
    return { hostname: trimmed, port: null };
  }
}

function resolveBrowserOrigin(): { origin: string; host: string; protocol: string; hostname: string; port: number | null } {
  if (typeof window === 'undefined' || !window.location) {
    return {
      origin: 'http://127.0.0.1:8080',
      host: '127.0.0.1:8080',
      protocol: 'http:',
      hostname: '127.0.0.1',
      port: 8080,
    };
  }
  const { protocol, host, origin } = window.location;
  if ((protocol === 'http:' || protocol === 'https:') && host) {
    const { hostname, port } = extractHostPort(host);
    const effectivePort = port ?? (protocol === 'https:' ? 443 : 80);
    return {
      origin: `${protocol}//${host}`,
      host,
      protocol,
      hostname,
      port: effectivePort,
    };
  }
  if (origin && origin !== 'null' && /^https?:\/\//i.test(origin)) {
    const clean = origin.replace(/\/+$/, '');
    const parsed = extractHostPort(clean);
    const proto = clean.startsWith('https://') ? 'https:' : 'http:';
    return {
      origin: clean,
      host: parsed.port ? `${parsed.hostname}:${parsed.port}` : parsed.hostname,
      protocol: proto,
      hostname: parsed.hostname,
      port: parsed.port ?? (proto === 'https:' ? 443 : 80),
    };
  }
  return {
    origin: 'http://127.0.0.1:8080',
    host: '127.0.0.1:8080',
    protocol: 'http:',
    hostname: '127.0.0.1',
    port: 8080,
  };
}

/**
 * Single source of truth for P1-04 onboarding commands across Copy, AI Prompt, Doctor, and Setup instructions.
 */
export function resolveInstanceContext(health?: HealthResponse | null): InstanceOnboardingContext {
  const browser = resolveBrowserOrigin();
  const listen = health?.listen;
  const listenAddr = listen?.addr?.trim() || browser.host;
  const listenParsed = extractHostPort(listenAddr);
  const browserLoopback = isLoopbackHostname(browser.hostname);
  const isHttps = browser.protocol === 'https:';

  // Detect reverse proxy vs LAN remote vs local default/custom port
  const browserLooksReverseProxy =
    !browserLoopback &&
    (isHttps ||
      Boolean(listen?.addr && listenParsed.port && browser.port && listenParsed.port !== browser.port) ||
      listen?.mode === 'loopback');

  const isLanRemote = !browserLoopback && !browserLooksReverseProxy;

  const listenPort = parsePortNumber(listen?.port);

  // Determine the exact local bind address for `-serve`
  const effectiveLocalServeAddr =
    listen?.addr && !listen.addr.startsWith('0.0.0.0:') && !listen.addr.startsWith('[::]:')
      ? listen.addr
      : browserLoopback
        ? browser.host
        : `127.0.0.1:${listenPort ?? listenParsed.port ?? 8080}`;

  const effectivePort =
    listenPort ??
    (browserLoopback ? browser.port : listenParsed.port) ??
    8080;

  const isCustomPort =
    typeof listen?.is_custom_port === 'boolean'
      ? listen.is_custom_port
      : effectivePort !== 8080;

  let topology: AccessTopology = 'local_default';
  let topologyLabel = '本机默认端口';
  if (browserLooksReverseProxy) {
    topology = 'reverse_proxy';
    topologyLabel = '反向代理入口';
  } else if (isLanRemote || listen?.mode === 'lan') {
    topology = 'lan_remote';
    topologyLabel = '局域网 / 远程实例';
  } else if (isCustomPort) {
    topology = 'local_custom_port';
    topologyLabel = `本机自定义端口 (${effectivePort})`;
  }

  const origin = browser.origin;
  const openaiBase = `${origin}/v1`;

  const normalizeServeFlag = (cmd: string): string => cmd.replace(/\s-serve\b/g, ' --serve');

  const wrapPrefix = listen?.recommended_wrap_prefix?.trim()
    ? normalizeServeFlag(listen.recommended_wrap_prefix.trim())
    : isCustomPort
      ? `babel wrap --serve ${effectiveLocalServeAddr}`
      : 'babel wrap';

  const doctorCmd = listen?.recommended_doctor_cmd?.trim()
    ? normalizeServeFlag(listen.recommended_doctor_cmd.trim())
    : isCustomPort
      ? `babel doctor --serve ${effectiveLocalServeAddr}`
      : 'babel doctor';

  const installPrefix = isCustomPort
    ? `babel install --serve ${effectiveLocalServeAddr}`
    : 'babel install';

  return {
    origin,
    openaiBase,
    host: browser.host,
    listenAddr,
    port: effectivePort,
    isLoopback: browserLoopback,
    isHttps,
    isCustomPort,
    topology,
    topologyLabel,
    wrapPrefix,
    doctorCmd,
    installPrefix,
    lanUrls: listen?.lan_urls ?? [],
    claudeInstallCmd: `${installPrefix} --target claude`,
    codexInstallCmd: `${installPrefix} --target codex`,
    geminiInstallCmd: `${installPrefix} --target gemini`,
    claudeWrapCmd: `${wrapPrefix} -- claude`,
    codexWrapCmd: `${wrapPrefix} -- codex`,
    geminiWrapCmd: `${wrapPrefix} -- gemini`,
    claudeEnvCmd: `export ANTHROPIC_BASE_URL="${origin}"`,
    codexEnvCmd: `export OPENAI_BASE_URL="${openaiBase}"`,
    geminiEnvCmd: `export GOOGLE_GEMINI_BASE_URL="${origin}"`,
    claudePowerShellCmd: `$env:ANTHROPIC_BASE_URL="${origin}"`,
    codexPowerShellCmd: `$env:OPENAI_BASE_URL="${openaiBase}"`,
    geminiPowerShellCmd: `$env:GOOGLE_GEMINI_BASE_URL="${origin}"`,
    healthCurlCmd: `curl -s ${origin}/healthz`,
    corsRestartCmd: `BABEL_PROXY_ALLOWED_ORIGINS="${origin}" babel serve ${listenAddr}`,
  };
}

export type AiClientTarget = 'claude' | 'codex' | 'gemini' | 'desktop' | 'sdk';

export function buildAiSetupPrompt(target: AiClientTarget, ctx: InstanceOnboardingContext): string {
  const remoteNote =
    ctx.topology === 'reverse_proxy'
      ? `注意：当前控制台通过反向代理 ${ctx.origin} 访问。远端客户端请使用环境变量直连；若在运行 Babel 的本机启动 CLI，请使用 \`${ctx.wrapPrefix}\`。`
      : ctx.topology === 'lan_remote'
        ? `注意：当前为局域网/远程实例（${ctx.origin}）。其他设备请使用环境变量直连，确保客户端能访问该地址。`
        : ctx.isCustomPort
          ? `注意：当前 Babel 运行在自定义端口 ${ctx.listenAddr}（非默认 8080），必须携带 \`--serve ${ctx.listenAddr}\` 以免连接到其他实例。`
          : `当前 Babel 运行在默认地址 ${ctx.origin}，\`babel wrap\` 会自动复用该健康实例，也可用 \`babel install\` 一键写入可逆配置（\`babel uninstall\` 随时还原）。`;

  const clientLineMap: Record<AiClientTarget, string> = {
    claude: `目标客户端：Claude Code。可运行 \`${ctx.claudeInstallCmd}\` 一键可逆接入（随时 \`babel uninstall\` 还原），或单次会话执行 \`${ctx.claudeWrapCmd}\`，或设置环境变量 \`${ctx.claudeEnvCmd}\`。若尚未配置 Anthropic 上游，请执行 \`cd ~ && babel --profile main --upstream-anthropic https://api.anthropic.com --save-config\`（中转站请替换为对应地址）。`,
    codex: `目标客户端：Codex CLI。可运行 \`${ctx.codexInstallCmd}\` 一键可逆接入（随时 \`babel uninstall\` 还原），或单次会话执行 \`${ctx.codexWrapCmd}\`，或设置环境变量 \`${ctx.codexEnvCmd}\`。务必通过 \`--upstream-openai\` 显式配置上游（官方为 https://api.openai.com/v1，或你的中转站地址）。`,
    gemini: `目标客户端：Gemini CLI。可运行 \`${ctx.geminiInstallCmd}\` 一键可逆接入（随时 \`babel uninstall\` 还原），或单次会话执行 \`${ctx.geminiWrapCmd}\`，或设置环境变量 \`${ctx.geminiEnvCmd}\`。若尚未配置 Gemini 上游，请执行 \`cd ~ && babel --profile main --upstream-gemini https://generativelanguage.googleapis.com --save-config\`。`,
    desktop: `目标客户端：Cline / Cherry Studio。请在客户端配置中保持原 API Key 与模型名不变，将 Base URL 设为 ${ctx.openaiBase}（OpenAI 协议）或 ${ctx.origin}（Anthropic 协议）。若客户端携带 Origin 触发 CORS 拦截，请使用 \`${ctx.corsRestartCmd}\` 重启 Babel。`,
    sdk: `目标客户端：OpenAI SDK（Python / Node.js）。保持原有 api_key 与 model 不变，将 base_url / baseURL 改为 "${ctx.openaiBase}"，并确认 Babel 已显式配置 --upstream-openai。`,
  };

  return [
    '请帮我把客户端接入当前运行的 Babel Compiler 透明代理，不要改动原有 API Key 或模型名，也不要手改 ~/.babel_config.json。',
    '',
    `1. 当前实例入口：${ctx.origin}（OpenAI 兼容路径：${ctx.openaiBase}；监听：${ctx.listenAddr}；模式：${ctx.topologyLabel}）`,
    `   ${remoteNote}`,
    `2. ${clientLineMap[target]}`,
    '3. 验证步骤：',
    `   a) 运行 \`${ctx.doctorCmd} --json\`，确认 proxy=pass 且对应协议的 upstreams.detail 显示「显式配置」。`,
    `   b) 在客户端发送一条测试消息后运行 \`${ctx.healthCurlCmd}\`，确认 metrics.requests_total 增长。`,
    `   c) 打开 ${ctx.origin} →「透明代理」核对请求详情与节省统计（如需升级版本可运行 \`babel upgrade\`）。`,
  ].join('\n');
}
