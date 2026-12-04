    function renderCircuitStatus(circuit) {
        if (!circuit) return;
        const pill = document.getElementById('circuitStatusPill');
        const resetBtn = document.getElementById('resetCircuitBtn');

        if (circuit.state === 'OPEN') {
            pill.className = 'cb-pill cb-open';
            pill.textContent = `熔断直通 OPEN (剩余 ${circuit.remaining_sec}s)`;
            resetBtn.classList.remove('hidden');
        } else if (circuit.state === 'HALF-OPEN') {
            pill.className = 'cb-pill cb-half';
            pill.textContent = '熔断探测 HALF-OPEN';
            resetBtn.classList.remove('hidden');
        } else {
            pill.className = 'cb-pill cb-closed';
            pill.textContent = `熔断器 CLOSED (${circuit.failures}/${circuit.threshold})`;
            resetBtn.classList.add('hidden');
        }
    }

    async function toggleLogRedaction(enabled) {
        try {
            await fetchJSON('/api/logs', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ action: 'toggle_redact', enabled })
            });
        } catch (e) {}
    }

    async function resetCircuitBreaker() {
        try {
            const res = await fetchJSON('/api/logs', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ action: 'reset_circuit' })
            });
            renderCircuitStatus(res.circuit);
        } catch (e) {}
    }

    let latestProxyMetrics = null;
    let latestProxySpeed = null;
    let latestProxyROI = null;
    let latestProxyBreakdown = null;
    let latestProxyLogs = [];
    let proxyLogFilter = 'all';

    function setProxyLogFilter(filterName) {
        proxyLogFilter = filterName || 'all';
        for (const key of ['all', 'adopted', 'local_fast', 'dry_run', 'kept_original', 'system_tools']) {
            const btn = document.getElementById(`filterBtn-${key}`);
            if (btn) btn.classList.toggle('active', key === proxyLogFilter);
        }
        renderFilteredProxyLogs();
    }

    async function runProxyDryRunProbe() {
        const btn = document.getElementById('proxyDryRunProbeBtn');
        const hint = document.getElementById('policySaveHint');
        const active = serverConfig.profiles?.[selectedCompileProfileName()] || {};
        if (btn) {
            btn.disabled = true;
            btn.textContent = '探测中...';
        }
        try {
            const t0 = Date.now();
            const probeSystem = [
                'Please note that   every production change must retain rollback metadata and audit logs.',
                '',
                '---',
                '',
                '| Check | Rule |',
                '| :---- | :--- |',
                '| `sig` | HMAC-SHA256 |'
            ].join('\n');
            const res = await fetch('/v1/chat/completions', {
                method: 'POST',
                headers: {
                    'Content-Type': 'application/json',
                    'Authorization': 'Bearer babel-dry-run-probe',
                    'X-Babel-Dry-Run': '1'
                },
                body: JSON.stringify({
                    model: active.model || 'gpt-4o-mini',
                    max_tokens: 1,
                    messages: [
                        { role: 'system', content: probeSystem },
                        { role: 'user', content: 'Say ok.' }
                    ]
                })
            });
            const dt = Date.now() - t0;
            const babelStatus = res.headers?.get('X-Babel-Status') || 'processed';
            const savedHdr = res.headers?.get('X-Babel-Dry-Run-Saved-Tokens') || '0';
            if (hint) {
                hint.style.color = res.ok ? 'var(--emerald-light)' : 'var(--gold-soft)';
                hint.textContent = res.ok
                    ? `Dry-Run 链路探测成功（HTTP ${res.status} · ${babelStatus} · 可省 ${savedHdr} tok · ${dt}ms）`
                    : `代理已处理并记录 Dry-Run 块（${babelStatus} · 可省 ${savedHdr} tok）；上游返回 HTTP ${res.status}（需真实业务 Key 放行上游）`;
            }
            await loadLogs();
        } catch (e) {
            if (hint) {
                hint.style.color = 'var(--rose)';
                hint.textContent = `代理探测异常：${e.message || '请求失败'}`;
            }
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.textContent = '测试代理链路 (Dry-Run)';
            }
        }
    }

    let latestProxySetup = null;
    const proxyGuideState = { client: 'claude', os: 'unix' };
    const proxyGuideInstances = new Map();

    function getProxyGuideOrigin() {
        return (typeof window !== 'undefined' && window.location && window.location.origin)
            ? window.location.origin
            : 'http://127.0.0.1:8080';
    }

    function getProxyGuideProtocolLabel(protocol) {
        if (protocol === 'anthropic') return 'Anthropic';
        if (protocol === 'gemini') return 'Gemini';
        return 'OpenAI';
    }

    function getProxyGuideClients(origin) {
        return [
            { id: 'claude', label: 'Claude Code', protocol: 'anthropic', env: 'ANTHROPIC_BASE_URL', val: origin, launch: 'claude' },
            { id: 'codex', label: 'Codex CLI', protocol: 'openai', env: 'OPENAI_BASE_URL', val: `${origin}/v1`, launch: 'codex' },
            { id: 'gemini', label: 'Gemini CLI', protocol: 'gemini', env: 'GOOGLE_GEMINI_BASE_URL', val: origin, launch: 'gemini' },
            { id: 'gui', label: 'Cursor / Cline / Cherry Studio', protocol: 'openai' },
            { id: 'sdk', label: 'Python / Node SDK', protocol: 'openai' },
            { id: 'curl', label: 'curl 自测', protocol: 'openai' }
        ];
    }

    function buildProxyGuideEnvCode(c, os) {
        if (os === 'powershell') {
            return [
                '# 当前窗口临时生效',
                `$env:${c.env} = "${c.val}"`,
                c.launch,
                '',
                '# 永久生效（新开窗口后生效）',
                `setx ${c.env} "${c.val}"`,
                '',
                '# 撤销，恢复直连',
                `Remove-Item Env:${c.env}`,
                `[Environment]::SetEnvironmentVariable("${c.env}", $null, "User")`
            ].join('\n');
        }
        return [
            '# 当前终端临时生效',
            `export ${c.env}="${c.val}"`,
            c.launch,
            '',
            '# 永久生效（zsh；bash 改为 ~/.bashrc）',
            `echo 'export ${c.env}="${c.val}"' >> ~/.zshrc`,
            '',
            '# 撤销，恢复直连',
            `unset ${c.env}`
        ].join('\n');
    }

    function buildProxyAIPrompt() {
        const origin = getProxyGuideOrigin();
        const host = origin.replace(/^https?:\/\//, '');
        const clients = getProxyGuideClients(origin);
        const c = clients.find(item => item.id === proxyGuideState.client) || clients[0];
        const protoLabel = getProxyGuideProtocolLabel(c.protocol);
        const isPS = proxyGuideState.os === 'powershell';
        const osLabel = isPS ? 'Windows PowerShell' : 'macOS / Linux（zsh / bash）';
        const upstream = describeProxyUpstream(c.protocol, latestProxySetup);
        const officialUrls = {
            openai: 'https://api.openai.com/v1',
            anthropic: 'https://api.anthropic.com',
            gemini: 'https://generativelanguage.googleapis.com'
        };
        const requestCount = Number(latestProxyBreakdown?.by_protocol?.[c.protocol]?.requests) || 0;

        const activeProfile = serverConfig?.profiles?.[serverConfig?.active_profile];
        const compilerUrl = latestProxySetup?.compiler_url || activeProfile?.base_url || '（未读取到）';
        let compilerKeyText = '未知（请提醒我在 Babel 网页「设置 → 模型配置」确认已保存 API Key）';
        if (activeProfile && activeProfile.has_api_key === true) compilerKeyText = '已保存 API Key';
        else if (activeProfile && activeProfile.has_api_key === false) compilerKeyText = '未保存 API Key：压缩不会生效，请提醒我在 Babel 网页「设置 → 模型配置」中填写';

        const lines = [];
        lines.push(`你是我的本机配置助手。请帮我把「${c.label}」接入我电脑上正在运行的 Babel 透明代理。请严格依据下面的实时信息操作，不要猜测端口、地址或命令。`);
        lines.push('');
        lines.push('## 背景：Babel 是什么');
        lines.push('Babel 是运行在我电脑上的本地中间人：客户端 → Babel（压缩冗余提示词）→ 我原来的模型服务商（称为「上游」）。');
        lines.push('- 客户端自带的 API Key 会原样透传给上游，Babel 不保存、不借用。');
        lines.push('- Babel 的「编译模型」只负责压缩与校验，和上游是两个独立角色，不要混用。');
        lines.push('');
        lines.push('## 当前实时状态（从 Babel 网页读取）');
        lines.push(`- Babel 服务地址：${origin}（已在运行；不要再启动新实例，也不要改端口）`);
        lines.push(`- 要接入的客户端：${c.label}（${protoLabel} 协议）`);
        lines.push(`- 我的系统终端：${osLabel}`);
        lines.push(`- ${protoLabel} 上游：${upstream.text}`);
        lines.push(`- 编译模型：${compilerUrl}（${compilerKeyText}）`);
        lines.push(`- Babel 已收到的 ${protoLabel} 请求：${requestCount} 条`);
        lines.push('');
        lines.push('## 请按顺序完成');

        lines.push('');
        lines.push('### 第 1 步：确认上游');
        if (upstream.state === 'ok') {
            lines.push('上游已配置，跳过此步。');
        } else {
            lines.push('上游尚未就绪。请先问我：我原本用的是官方服务还是中转站？');
            lines.push(`- 官方地址：${officialUrls[c.protocol]}；如果是中转站，请向我索要中转站的基址。`);
            lines.push('- 然后让我在 Babel 网页「透明代理 → 接入向导 → 第 1 步」点击「填入官方地址并打开设置」，确认或替换为中转站地址后点击保存（保存后立即生效，无需重启 Babel）。');
            lines.push('- 不要自行编辑 Babel 的配置文件。');
            lines.push(`- 如果我不想配置上游：可以改用 babel wrap -- ${c.launch || '<客户端命令>'}，它会启动独立的临时代理并自动沿用我原来的上游，但请求记录不会显示在当前这个 Babel 网页中。`);
        }

        lines.push('');
        lines.push('### 第 2 步：让客户端指向 Babel');
        if (c.env) {
            lines.push(`方式一（推荐，一条命令）：babel wrap -serve ${host} -- ${c.launch}`);
            lines.push('- babel 指 Babel 程序本体；如果它不在 PATH 中，请先在我电脑上找到我下载解压后的 babel 可执行文件（Windows 为 babel.exe），使用完整路径执行。');
            lines.push(`方式二（手动设置环境变量，${osLabel}）：`);
            lines.push('```');
            lines.push(buildProxyGuideEnvCode(c, proxyGuideState.os));
            lines.push('```');
            lines.push('永久生效前请先征得我的同意，并告诉我写入了哪个文件。');
        } else if (c.id === 'gui') {
            lines.push('请指导我在客户端设置界面完成（你无法替我点击时，就逐步告诉我点哪里）：');
            lines.push('1. 打开客户端设置里的模型 / API Provider；');
            lines.push('2. 选择 OpenAI 兼容（或 Anthropic）；');
            lines.push(`3. Base URL 改为 ${origin}/v1（Anthropic 协议填 ${origin}）；`);
            lines.push('4. API Key 填我原来服务商的 Key，模型名保持不变。');
            lines.push('注意：Cursor 的自定义 Base URL 由 Cursor 云端发起请求，访问不到我本机的 127.0.0.1；Cline、Cherry Studio 等本地客户端可以直接使用。');
            lines.push(`若客户端报跨源（CORS）错误，需要用 BABEL_PROXY_ALLOWED_ORIGINS="<客户端的 Origin>" babel -serve ${host} 重启 Babel。`);
        } else if (c.id === 'sdk') {
            lines.push(`把 SDK 的 base_url / baseURL 设置为 ${origin}/v1，api_key 保持我原来服务商的 Key。例如：`);
            lines.push('```python');
            lines.push(`from openai import OpenAI\nclient = OpenAI(base_url="${origin}/v1", api_key="我原来的 OpenAI Key")`);
            lines.push('```');
            lines.push('```js');
            lines.push(`import OpenAI from "openai";\nconst client = new OpenAI({ baseURL: "${origin}/v1", apiKey: "我原来的 OpenAI Key" });`);
            lines.push('```');
        } else {
            lines.push(`向 ${origin}/v1/chat/completions 发送一条带请求头 X-Babel-Dry-Run: true 的测试请求（Authorization 使用我自己的上游 Key，由我亲自填入），然后查看响应头 X-Babel-Status：adopted = 已压缩，dry-run-hit = 测算可压缩，passthrough = 原文透传。`);
        }
        lines.push('- 不要读取、修改、导出或打印我的任何 API Key；客户端原来怎么登录 / 配置 Key 就保持原样。');

        lines.push('');
        lines.push('### 第 3 步：验证');
        lines.push(`- 让我用客户端正常发一条消息，然后运行 curl -s ${origin}/healthz ，确认 metrics.requests_total 增加；或让我在 Babel 网页「透明代理」页查看是否出现拦截记录。`);
        lines.push('- 第一次请求显示「原文透传」是正常的：新文本先在后台预热，从第 2 次起命中缓存才会压缩；短于 150 字符的文本不会压缩。');

        lines.push('');
        lines.push('### 出错时按下表处理');
        lines.push('- HTTP 400 且提示未配置上游 → 回到第 1 步。');
        lines.push('- HTTP 401 → 客户端没有携带上游 API Key，检查客户端原本的登录 / Key 配置（Babel 不会借用编译模型的 Key）。');
        lines.push(`- connection refused → Babel 未运行或地址不一致，正确地址是 ${origin}。`);
        lines.push('- 跨源 / CORS 被拒 → 用 BABEL_PROXY_ALLOWED_ORIGINS 放行客户端来源后重启 Babel。');
        lines.push('- Babel 网页显示「熔断器 OPEN」→ 编译模型连续失败，提醒我检查「设置 → 模型配置」后点击「立即恢复编译」。');

        if (c.env) {
            lines.push('');
            lines.push('### 撤销方式');
            lines.push(isPS ? `Remove-Item Env:${c.env}（若做过永久设置，再执行 [Environment]::SetEnvironmentVariable("${c.env}", $null, "User")）` : `unset ${c.env}（若写入过 ~/.zshrc 或 ~/.bashrc，请删除对应那一行）`);
        }

        lines.push('');
        lines.push('完成后请告诉我：你做了哪些修改、写入了哪些文件、以及如何撤销。');
        return lines.join('\n');
    }

    function refreshProxyGuidePrompts() {
        let text = null;
        for (const reg of proxyGuideInstances.values()) {
            if (!reg.promptPre) continue;
            if (text === null) text = buildProxyAIPrompt();
            reg.promptPre.textContent = text;
        }
    }

    function createGuideCodeBlock(codeText) {
        const wrap = document.createElement('div');
        wrap.className = 'guide-code-wrap';
        const pre = document.createElement('pre');
        pre.className = 'quickstart-code';
        pre.textContent = codeText;
        const copyBtn = document.createElement('button');
        copyBtn.type = 'button';
        copyBtn.className = 'btn guide-copy-btn';
        copyBtn.textContent = '复制';
        copyBtn.onclick = () => copyTextWithFeedback(codeText, copyBtn, '复制');
        wrap.appendChild(pre);
        wrap.appendChild(copyBtn);
        return wrap;
    }

    function createGuideStep(num, titleText) {
        const step = document.createElement('div');
        step.className = 'guide-step';
        const head = document.createElement('div');
        head.className = 'guide-step-head';
        const badge = document.createElement('span');
        badge.className = 'guide-step-no';
        badge.textContent = String(num);
        const title = document.createElement('span');
        title.className = 'guide-step-title';
        title.textContent = titleText;
        head.appendChild(badge);
        head.appendChild(title);
        const body = document.createElement('div');
        body.className = 'guide-step-body';
        step.appendChild(head);
        step.appendChild(body);
        return { step, body };
    }

    function applyProxyGuideSelection() {
        for (const reg of proxyGuideInstances.values()) {
            for (const [id, tabBtn] of reg.clientTabs) {
                const active = id === proxyGuideState.client;
                tabBtn.classList.toggle('active', active);
                tabBtn.setAttribute('aria-pressed', String(active));
            }
            for (const [id, panel] of reg.clientPanels) {
                panel.classList.toggle('hidden', id !== proxyGuideState.client);
            }
            for (const [os, osBtn] of reg.osButtons) {
                const active = os === proxyGuideState.os;
                osBtn.classList.toggle('active', active);
                osBtn.setAttribute('aria-pressed', String(active));
            }
            for (const item of reg.osBlocks) {
                item.el.classList.toggle('hidden', item.os !== proxyGuideState.os);
            }
        }
        refreshProxyGuidePrompts();
    }

    function selectProxyGuideClient(id) {
        if (!['claude', 'codex', 'gemini', 'gui', 'sdk', 'curl'].includes(id)) return;
        proxyGuideState.client = id;
        applyProxyGuideSelection();
    }

    function selectProxyGuideOS(os) {
        if (os !== 'unix' && os !== 'powershell') return;
        proxyGuideState.os = os;
        applyProxyGuideSelection();
    }

    function describeProxyUpstream(protocol, setup) {
        const label = getProxyGuideProtocolLabel(protocol);
        if (!setup) {
            return { state: 'unknown', text: '暂未读取到上游状态，稍后自动刷新', url: '' };
        }
        const specific = protocol === 'openai'
            ? (setup.upstream_openai || '')
            : (protocol === 'anthropic' ? (setup.upstream_anthropic || '') : (setup.upstream_gemini || ''));
        if (String(specific).trim()) {
            const url = String(specific).trim();
            return { state: 'ok', text: `${label} 上游已配置：${url}`, url };
        }
        if (String(setup.upstream_url || '').trim()) {
            const url = String(setup.upstream_url).trim();
            return { state: 'ok', text: `使用通用上游：${url}`, url };
        }
        if (protocol === 'openai') {
            return {
                state: 'fallback',
                text: `未单独配置 OpenAI 上游：请求将转发到编译模型地址 ${setup.compiler_url || '（未设置）'}。若客户端原本连接 OpenAI 官方或其他服务，请填写 OpenAI 上游。`,
                url: ''
            };
        }
        return { state: 'missing', text: `未配置 ${label} 上游：请求会被拒绝（HTTP 400）`, url: '' };
    }

    function updateProxyGuideStatus() {
        for (const reg of proxyGuideInstances.values()) {
            for (const row of reg.upstreamRows) {
                const info = describeProxyUpstream(row.protocol, latestProxySetup);
                row.textEl.textContent = info.text;
                if (info.state === 'ok') row.dotEl.className = 'guide-dot is-ok';
                else if (info.state === 'fallback') row.dotEl.className = 'guide-dot is-warn';
                else if (info.state === 'missing') row.dotEl.className = 'guide-dot is-error';
                else row.dotEl.className = 'guide-dot is-muted';
                row.btn.classList.toggle('hidden', info.state === 'ok');
            }
            for (const row of reg.verifyRows) {
                const label = getProxyGuideProtocolLabel(row.protocol);
                const count = Number(latestProxyBreakdown?.by_protocol?.[row.protocol]?.requests) || 0;
                if (count > 0) {
                    row.dotEl.className = 'guide-dot is-ok';
                    row.textEl.textContent = `已收到 ${count} 条 ${label} 请求，下方拦截记录可查看每条的压缩结果`;
                } else {
                    row.dotEl.className = 'guide-dot is-muted';
                    row.textEl.textContent = `等待第一条 ${label} 请求…本页每 3 秒自动刷新`;
                }
            }
        }
        refreshProxyGuidePrompts();
    }

    function openProxyUpstreamSetup(protocol) {
        toggleConfigModal(true);
        const mapping = {
            openai: { id: 'cfgUpstreamOpenAI', url: 'https://api.openai.com/v1' },
            anthropic: { id: 'cfgUpstreamAnthropic', url: 'https://api.anthropic.com' },
            gemini: { id: 'cfgUpstreamGemini', url: 'https://generativelanguage.googleapis.com' }
        };
        const target = mapping[protocol];
        if (!target) return;
        const input = document.getElementById(target.id);
        if (!input) return;
        if (!String(input.value || '').trim()) {
            input.value = target.url;
        }
        input.focus?.();
    }

    async function copyTextWithFeedback(text, btn, defaultLabel) {
        if (!btn) return;
        try {
            if (!navigator.clipboard?.writeText) throw new Error('Clipboard unavailable');
            await navigator.clipboard.writeText(text);
            btn.textContent = '已复制';
            setTimeout(() => { btn.textContent = defaultLabel; }, 1500);
        } catch (err) {
            btn.textContent = '复制失败';
            setTimeout(() => { btn.textContent = defaultLabel; }, 1500);
        }
    }

    async function copyEndpoint(elementId, btn) {
        const el = document.getElementById(elementId);
        if (!el) return;
        await copyTextWithFeedback(el.textContent || '', btn, '复制');
    }

    function renderProxyGuide(container, key = 'panel') {
        if (!container) return;
        container.innerHTML = '';

        const origin = getProxyGuideOrigin();
        const host = origin.replace(/^https?:\/\//, '');

        const root = document.createElement('div');
        root.className = 'guide';

        const reg = {
            root,
            clientTabs: new Map(),
            clientPanels: new Map(),
            osButtons: new Map(),
            osBlocks: [],
            upstreamRows: [],
            verifyRows: []
        };

        // 1. 头部：标题 + 原理说明 + 系统切换
        const header = document.createElement('div');
        header.className = 'guide-header';

        const headerText = document.createElement('div');
        const title = document.createElement('div');
        title.className = 'guide-title';
        title.textContent = '接入向导 · 3 步把客户端接到 Babel';
        const sub = document.createElement('p');
        sub.className = 'guide-sub';
        sub.textContent = 'Babel 是你本机上的中间人：客户端 → Babel（压缩冗余文本）→ 你原来的服务商。API Key 由客户端原样透传，Babel 不保存、不借用。';
        headerText.appendChild(title);
        headerText.appendChild(sub);

        const osSeg = document.createElement('div');
        osSeg.className = 'segmented guide-os';
        osSeg.setAttribute('role', 'group');
        osSeg.setAttribute('aria-label', '操作系统终端切换');
        for (const osItem of [
            { id: 'unix', label: 'macOS / Linux' },
            { id: 'powershell', label: 'Windows PowerShell' }
        ]) {
            const osBtn = document.createElement('button');
            osBtn.type = 'button';
            osBtn.className = 'segmented-btn';
            osBtn.textContent = osItem.label;
            osBtn.onclick = () => selectProxyGuideOS(osItem.id);
            osSeg.appendChild(osBtn);
            reg.osButtons.set(osItem.id, osBtn);
        }
        header.appendChild(headerText);
        header.appendChild(osSeg);
        root.appendChild(header);

        // AI 协助接入：基于实时状态生成可直接粘贴给 AI 助手的提示词
        const aiBox = document.createElement('div');
        aiBox.className = 'guide-ai';
        const aiRow = document.createElement('div');
        aiRow.className = 'guide-ai-row';
        const aiText = document.createElement('div');
        aiText.className = 'guide-ai-text';
        const aiTitle = document.createElement('strong');
        aiTitle.textContent = '让 AI 帮你配';
        const aiDesc = document.createElement('span');
        aiDesc.textContent = '：先在下方选好客户端和系统，再点按钮，把内容粘贴给 Claude Code、Cursor、ChatGPT 等 AI 助手。提示词已包含本机端口、上游状态与逐步命令，AI 不用再翻项目文档。';
        aiText.appendChild(aiTitle);
        aiText.appendChild(aiDesc);
        const aiBtn = document.createElement('button');
        aiBtn.type = 'button';
        aiBtn.className = 'btn btn-primary';
        aiBtn.textContent = '复制给 AI 的配置提示词';
        aiBtn.onclick = () => copyTextWithFeedback(buildProxyAIPrompt(), aiBtn, '复制给 AI 的配置提示词');
        aiRow.appendChild(aiText);
        aiRow.appendChild(aiBtn);
        aiBox.appendChild(aiRow);
        const aiPreview = document.createElement('details');
        aiPreview.className = 'guide-ai-preview';
        const aiPreviewSummary = document.createElement('summary');
        aiPreviewSummary.textContent = '预览将要复制的内容（复制失败时可手动全选复制）';
        const aiPre = document.createElement('pre');
        aiPre.className = 'quickstart-code guide-ai-pre';
        aiPreview.appendChild(aiPreviewSummary);
        aiPreview.appendChild(aiPre);
        aiBox.appendChild(aiPreview);
        root.appendChild(aiBox);
        reg.promptPre = aiPre;

        // 2. 客户端选项卡
        const clients = getProxyGuideClients(origin);

        const tabRow = document.createElement('div');
        tabRow.className = 'guide-tabs';
        for (const c of clients) {
            const tabBtn = document.createElement('button');
            tabBtn.type = 'button';
            tabBtn.className = 'guide-tab';
            tabBtn.textContent = c.label;
            tabBtn.onclick = () => selectProxyGuideClient(c.id);
            tabRow.appendChild(tabBtn);
            reg.clientTabs.set(c.id, tabBtn);
        }
        root.appendChild(tabRow);

        // 3. 每个客户端的 3 步引导面板
        const appendNote = (parent, text) => {
            const note = document.createElement('div');
            note.className = 'guide-note';
            note.textContent = text;
            parent.appendChild(note);
            return note;
        };

        for (const c of clients) {
            const panel = document.createElement('div');
            panel.className = 'guide-panel';

            // 第 1 步 · 确认上游
            const step1 = createGuideStep(1, '确认上游（Babel 压缩后把请求转发到哪里）');
            const upRow = document.createElement('div');
            upRow.className = 'guide-status';
            const upDot = document.createElement('span');
            upDot.className = 'guide-dot is-muted';
            const upText = document.createElement('span');
            upText.className = 'guide-status-text';
            const upBtn = document.createElement('button');
            upBtn.type = 'button';
            upBtn.className = 'btn btn-primary';
            upBtn.textContent = '填入官方地址并打开设置';
            upBtn.onclick = () => openProxyUpstreamSetup(c.protocol);
            upRow.appendChild(upDot);
            upRow.appendChild(upText);
            upRow.appendChild(upBtn);
            step1.body.appendChild(upRow);
            appendNote(step1.body, '在打开的「设置」页确认地址（用中转站就换成中转站地址），点击保存后立即生效，无需重启。');
            reg.upstreamRows.push({ protocol: c.protocol, textEl: upText, dotEl: upDot, btn: upBtn });
            panel.appendChild(step1.step);

            // 第 2 步 · 运行
            const step2 = createGuideStep(2, '运行');
            if (c.env) {
                const sub1 = document.createElement('div');
                sub1.className = 'guide-subhead';
                sub1.textContent = '方式一：一键托管（推荐）';
                step2.body.appendChild(sub1);
                step2.body.appendChild(createGuideCodeBlock(`babel wrap -serve ${host} -- ${c.launch}`));
                appendNote(step2.body, '命令里的 babel 指本程序；不在 PATH 中时换成完整路径（如 ./bin/babel）。');
                appendNote(step2.body, `不想配置上游？直接运行 babel wrap -- ${c.launch} 会启动独立临时代理并自动沿用你原来的上游，但它的记录不会出现在本页。`);

                const sub2 = document.createElement('div');
                sub2.className = 'guide-subhead';
                sub2.textContent = '方式二：手动设置环境变量';
                step2.body.appendChild(sub2);

                const unixBlock = createGuideCodeBlock(buildProxyGuideEnvCode(c, 'unix'));
                const psBlock = createGuideCodeBlock(buildProxyGuideEnvCode(c, 'powershell'));
                step2.body.appendChild(unixBlock);
                step2.body.appendChild(psBlock);
                reg.osBlocks.push({ os: 'unix', el: unixBlock }, { os: 'powershell', el: psBlock });
                appendNote(step2.body, 'API Key 不用改：客户端原来怎么登录/配置 Key 就怎么用。');
            } else if (c.id === 'gui') {
                const ol = document.createElement('ol');
                ol.className = 'guide-list';
                for (const txt of [
                    '打开客户端设置里的模型 / API Provider',
                    '选择 OpenAI 兼容（或 Anthropic）',
                    '把 Base URL 改成下面的地址',
                    'API Key 填你原来服务商的 Key，模型名保持不变'
                ]) {
                    const li = document.createElement('li');
                    li.textContent = txt;
                    ol.appendChild(li);
                }
                step2.body.appendChild(ol);
                step2.body.appendChild(createGuideCodeBlock(`Base URL（OpenAI 兼容）: ${origin}/v1\nBase URL（Anthropic）:   ${origin}`));
                appendNote(step2.body, '注意：Cursor 的自定义 Base URL 由 Cursor 云端发起请求，访问不到你本机的 127.0.0.1；Cline、Cherry Studio 等本地客户端可直接使用。若客户端报跨源（CORS）错误，用下面的命令重启 Babel 放行来源：');
                step2.body.appendChild(createGuideCodeBlock(`BABEL_PROXY_ALLOWED_ORIGINS="http://localhost:3000" babel -serve ${host}`));
            } else if (c.id === 'sdk') {
                const pyLabel = document.createElement('div');
                pyLabel.className = 'guide-subhead';
                pyLabel.textContent = 'Python OpenAI SDK';
                step2.body.appendChild(pyLabel);
                step2.body.appendChild(createGuideCodeBlock(`from openai import OpenAI\nclient = OpenAI(base_url="${origin}/v1", api_key="你原来的 OpenAI Key")`));

                const jsLabel = document.createElement('div');
                jsLabel.className = 'guide-subhead';
                jsLabel.textContent = 'Node / TypeScript OpenAI SDK';
                step2.body.appendChild(jsLabel);
                step2.body.appendChild(createGuideCodeBlock(`import OpenAI from "openai";\nconst client = new OpenAI({ baseURL: "${origin}/v1", apiKey: "你原来的 OpenAI Key" });`));
            } else if (c.id === 'curl') {
                const longPrompt = '请严格按照以下规范执行代码审查任务：第一，检查所有外部输入和边界条件是否完成校验；第二，确认核心状态变更是否具备原子性与幂等性保护；第三，排查异步任务或网络请求是否存在超时、重试失控及资源泄漏风险；第四，若发现潜在安全漏洞或性能瓶颈，请给出精确的代码位置、触发路径以及最小化修复方案，禁止在未验证前直接修改无关逻辑。';
                const curlCmd = [
                    `curl ${origin}/v1/chat/completions \\`,
                    '  -H "Content-Type: application/json" \\',
                    '  -H "Authorization: Bearer 你的上游 Key" \\',
                    '  -H "X-Babel-Dry-Run: true" \\',
                    `  -d '{"model":"gpt-4o-mini","messages":[{"role":"user","content":"${longPrompt}"}]}'`
                ].join('\n');
                step2.body.appendChild(createGuideCodeBlock(curlCmd));
                appendNote(step2.body, '看响应头 X-Babel-Status：adopted = 已压缩，dry-run-hit = 测算可压缩，passthrough = 原文透传；X-Babel-Saved-Tokens 为节省的 token。');
            }
            panel.appendChild(step2.step);

            // 第 3 步 · 验证
            const step3 = createGuideStep(3, '验证');
            const vRow = document.createElement('div');
            vRow.className = 'guide-status';
            const vDot = document.createElement('span');
            vDot.className = 'guide-dot is-muted';
            const vText = document.createElement('span');
            vText.className = 'guide-status-text';
            vRow.appendChild(vDot);
            vRow.appendChild(vText);
            step3.body.appendChild(vRow);

            const actionRow = document.createElement('div');
            actionRow.className = 'guide-actions';
            const probeBtn = document.createElement('button');
            probeBtn.type = 'button';
            probeBtn.className = 'btn';
            probeBtn.textContent = '发送一条测试请求 (Dry-Run)';
            probeBtn.onclick = () => runProxyDryRunProbe();
            const dryBtn = document.createElement('button');
            dryBtn.type = 'button';
            dryBtn.className = 'btn';
            dryBtn.textContent = '先开启 Dry-Run 观察模式（只测算不改写）';
            dryBtn.onclick = () => updateProxyPolicyField({ dry_run: true });
            actionRow.appendChild(probeBtn);
            actionRow.appendChild(dryBtn);
            step3.body.appendChild(actionRow);
            appendNote(step3.body, '第一次请求显示「原文透传」是正常的：新文本先在后台预热，从第 2 次起命中缓存才会压缩；短于 150 字符的文本不压缩。');
            reg.verifyRows.push({ protocol: c.protocol, textEl: vText, dotEl: vDot });
            panel.appendChild(step3.step);

            root.appendChild(panel);
            reg.clientPanels.set(c.id, panel);
        }

        // 4. 常见问题与排查
        const faq = document.createElement('details');
        faq.className = 'guide-faq';
        const faqSummary = document.createElement('summary');
        faqSummary.textContent = '常见问题与排查';
        faq.appendChild(faqSummary);
        const faqList = document.createElement('div');
        faqList.className = 'guide-faq-list';
        const faqItems = [
            ['HTTP 400 未配置上游', '按第 1 步填写对应上游。'],
            ['HTTP 401', '客户端没有带上游 API Key；Babel 不会借用编译模型的 Key。'],
            ['connection refused', `Babel 没在运行或端口不一致，当前地址为 ${origin}。`],
            ['跨源 / CORS 被拒', '见 Cursor / Cline / Cherry Studio 页签中的放行命令。'],
            ['熔断器 OPEN', '编译模型连续失败，检查模型配置后点页面上方的「立即恢复编译」。'],
            ['想零成本编译', '在「设置 → 模型配置」用本地 Ollama：BaseURL http://127.0.0.1:11434/v1/chat/completions，Key ollama，模型 qwen2.5:7b。'],
            ['如何撤销', '关闭终端或执行第 2 步里的撤销命令，即刻恢复直连。']
        ];
        for (const [q, a] of faqItems) {
            const item = document.createElement('div');
            item.className = 'guide-faq-item';
            const qEl = document.createElement('strong');
            qEl.textContent = q;
            const sep = document.createTextNode(' → ');
            const aEl = document.createElement('span');
            aEl.textContent = a;
            item.appendChild(qEl);
            item.appendChild(sep);
            item.appendChild(aEl);
            faqList.appendChild(item);
        }
        faq.appendChild(faqList);
        root.appendChild(faq);

        container.appendChild(root);
        proxyGuideInstances.set(key, reg);
        applyProxyGuideSelection();
        updateProxyGuideStatus();
    }

    function toggleQuickstartPanel(force) {
        const panel = document.getElementById('proxyQuickstartPanel');
        const btn = document.getElementById('quickstartToggleBtn');
        if (!panel) return;
        const willOpen = force !== undefined ? Boolean(force) : panel.classList.contains('hidden');
        if (willOpen) {
            renderProxyGuide(panel, 'panel');
            panel.classList.remove('hidden');
            if (btn) btn.textContent = '收起接入向导';
        } else {
            panel.classList.add('hidden');
            proxyGuideInstances.delete('panel');
            if (btn) btn.textContent = '接入向导';
        }
    }

    function renderProxyPolicy(speed) {
        latestProxySpeed = speed || latestProxySpeed;
        const banner = document.getElementById('dryRunBanner');
        if (!speed) {
            if (banner) banner.classList.add('hidden');
            return;
        }
        if (banner) banner.classList.toggle('hidden', !speed.dry_run);
        const setCheck = (id, val) => {
            const el = document.getElementById(id);
            if (el && typeof val === 'boolean') el.checked = val;
        };
        setCheck('policyDryRunCheck', speed.dry_run);
        setCheck('policySkipCacheCheck', speed.skip_cache_control);
        setCheck('policyCompressDevCheck', speed.compress_developer);
        setCheck('policyAsyncWarmupCheck', speed.async_warmup);
        setCheck('policyLocalFastCheck', speed.local_fast_path);
        setCheck('policyCompressToolResultsCheck', speed.compress_tool_results);

        const budgetSelect = document.getElementById('policyCompileBudgetSelect');
        if (budgetSelect && speed.compile_budget) {
            const budget = String(speed.compile_budget);
            const hasOption = Array.from(budgetSelect.options || []).some(opt => opt.value === budget);
            if (!hasOption && typeof Option === 'function') {
                budgetSelect.add(new Option(budget, budget, false, true));
            }
            budgetSelect.value = budget;
        }
        const minHitsInput = document.getElementById('policyWarmupMinHitsInput');
        if (minHitsInput && typeof speed.warmup_user_min_hits === 'number') {
            minHitsInput.value = String(speed.warmup_user_min_hits);
        }
        const domainsSelect = document.getElementById('policyDefaultDomainsSelect');
        if (domainsSelect && Array.isArray(speed.default_domains)) {
            const domVal = speed.default_domains.length ? speed.default_domains.join(',') : 'off';
            const hasDomOpt = Array.from(domainsSelect.options || []).some(opt => opt.value === domVal);
            if (!hasDomOpt && typeof Option === 'function') {
                domainsSelect.add(new Option(domVal, domVal, false, true));
            }
            domainsSelect.value = domVal;
        }
        const keepInput = document.getElementById('policyToolResultKeepInput');
        if (keepInput && typeof speed.tool_result_keep_recent === 'number') {
            keepInput.value = String(speed.tool_result_keep_recent);
        }
    }

    async function updateProxyPolicyField(patch) {
        const hint = document.getElementById('policySaveHint');
        try {
            const res = await fetchJSON('/api/logs', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ action: 'update_policy', ...patch })
            });
            if (res && res.proxy_speed) {
                renderProxyPolicy(res.proxy_speed);
                renderProxyMetrics(latestProxyMetrics, res.proxy_speed, latestProxyROI, latestProxyBreakdown);
            }
            if (hint) {
                hint.style.color = 'var(--emerald-light)';
                hint.textContent = '策略已生效（仅当前运行期有效）';
            }
            document.getElementById('logsError')?.classList.add('hidden');
        } catch (e) {
            if (hint) {
                hint.style.color = 'var(--rose)';
                hint.textContent = `策略更新失败：${e.message || '请求异常'}`;
            }
            const box = document.getElementById('logsError');
            if (box) {
                box.textContent = `代理策略更新失败：${e.message || '请求异常'}`;
                box.classList.remove('hidden');
            }
        }
    }

    function updateWarmupMinHitsPolicy(input) {
        const parsed = Number.parseInt(input?.value ?? '', 10);
        if (!Number.isFinite(parsed) || parsed < 0) return Promise.resolve();
        return updateProxyPolicyField({ warmup_user_min_hits: parsed });
    }

    function updateDefaultDomainsPolicy(val) {
        return updateProxyPolicyField({ default_domains: String(val || 'off') });
    }

    function updateToolResultKeepPolicy(input) {
        const parsed = Number.parseInt(input?.value ?? '', 10);
        if (!Number.isFinite(parsed) || parsed < 0 || parsed > 20) return Promise.resolve();
        return updateProxyPolicyField({ tool_result_keep_recent: parsed });
    }

    function redactDiagnosticText(text) {
        return String(text || '')
            .replace(/\bsk-(?:ant-|proj-)?[a-zA-Z0-9_-]{16,}\b/g, 'sk-***[REDACTED]')
            .replace(/\bAKIA[0-9A-Z]{16}\b/g, 'AKIA***[REDACTED]')
            .replace(/\bgh[pousr]_[a-zA-Z0-9]{20,}\b/g, 'gh*_***[REDACTED]')
            .replace(/\beyJ[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\b/g, 'eyJ***[JWT_REDACTED]')
            .replace(/(\bBearer\s+)[a-zA-Z0-9._\-+/=]{12,}/gi, '$1***[REDACTED]')
            .replace(/((?:api[_-]?key|secret[_-]?key|password|passwd|pwd|access[_-]?token|auth[_-]?token)\s*[:=]\s*["']?)[a-zA-Z0-9._\-+/=!@#$%^&*]{6,}(["']?)/gi, '$1***[REDACTED]$2');
    }

    function truncateDiagnosticSnippet(text, maxChars = 800) {
        const clean = redactDiagnosticText(text);
        if (clean.length <= maxChars) return clean;
        return `${clean.slice(0, maxChars)}\n... [truncated ${clean.length - maxChars} chars]`;
    }

    function buildProxyDiagnosticReport(item) {
        const policy = latestProxySpeed ? JSON.stringify(latestProxySpeed) : 'unknown';
        return [
            '### Babel Transparent Proxy Diagnostic',
            `- Log ID: ${item.id || ''}`,
            `- Timestamp: ${item.timestamp || ''}`,
            `- Protocol: ${item.protocol || ''}`,
            `- Role / Block: ${redactDiagnosticText(item.role || '')}`,
            `- Decision: ${item.decision || ''}`,
            `- Reason: ${redactDiagnosticText(item.reason || '')}`,
            `- Ratio: ${item.ratio || 'N/A'}`,
            `- Validation Method: ${item.validation_method || 'none'}`,
            `- Strategy: ${item.strategy || 'N/A'} | Elapsed: ${Number.isFinite(item.elapsed_ms) ? item.elapsed_ms + 'ms' : 'N/A'}`,
            `- Cache Hit: ${Boolean(item.cache_hit)} | Server Redacted: ${Boolean(item.redacted)}`,
            `- Runtime Policy: \`${policy}\``,
            '',
            '#### Original (redacted & bounded)',
            '```text',
            truncateDiagnosticSnippet(item.original || ''),
            '```',
            '',
            '#### Compiled / Forwarded Candidate (redacted & bounded)',
            '```text',
            truncateDiagnosticSnippet(item.compiled || ''),
            '```'
        ].join('\n');
    }

    async function copyProxyDiagnostic(item, btn) {
        await copyTextWithFeedback(buildProxyDiagnosticReport(item), btn, '复制脱敏诊断');
    }

    function renderProxyMetrics(metrics, speed, roi, breakdown) {
        latestProxyMetrics = metrics || latestProxyMetrics;
        latestProxySpeed = speed || latestProxySpeed;
        if (roi !== undefined) latestProxyROI = roi;
        if (breakdown !== undefined) latestProxyBreakdown = breakdown;
        roi = roi !== undefined ? roi : latestProxyROI;
        const bd = breakdown !== undefined ? breakdown : latestProxyBreakdown;
        const bar = document.getElementById('proxyMetricsBar');
        if (!bar) return;
        bar.innerHTML = '';
        if (!metrics && !speed && !roi) {
            bar.classList.add('hidden');
            return;
        }
        const addChip = (text, className = 'tag tag-role') => {
            const chip = document.createElement('span');
            chip.className = className;
            chip.textContent = text;
            bar.appendChild(chip);
        };
        if (metrics) {
            addChip(`请求 ${metrics.requests_total || 0}`);
            addChip(`采纳 ${metrics.adopted_total || 0}`);
            if ((metrics.adopted_saved_tokens_total || 0) > 0) {
                const orig = metrics.adopted_orig_tokens_total || 0;
                const saved = metrics.adopted_saved_tokens_total;
                const pct = orig > 0 ? ((saved / orig) * 100).toFixed(1) : '0.0';
                addChip(`实省 Token: ${saved} (-${pct}%)`, 'tag tag-roi');
            }
            if ((metrics.dry_run_total || 0) > 0) {
                const orig = metrics.dry_run_orig_tokens_total || 0;
                const potSaved = metrics.dry_run_potential_saved_tokens_total || 0;
                const pct = orig > 0 ? ((potSaved / orig) * 100).toFixed(1) : '0.0';
                addChip(`Dry-Run 预计可省: ${potSaved} (-${pct}%) · 命中 ${metrics.dry_run_would_adopt_total || 0}/${metrics.dry_run_total}`, 'tag tag-dryrun');
            }
            if (metrics.fast_path_hit_total) addChip(`快路径命中 ${metrics.fast_path_hit_total}`);
            if ((metrics.compile_samples_total || 0) > 0) {
                const slaPct = Math.round(((metrics.compile_under_2s_total || 0) / metrics.compile_samples_total) * 100);
                addChip(
                    `编译延迟 P50 ${metrics.compile_ms_p50 || 0}ms / P95 ${metrics.compile_ms_p95 || 0}ms (≤2s ${slaPct}%)`,
                    (metrics.compile_ms_p95 || 0) <= 2000 ? 'tag tag-roi' : 'tag tag-dryrun'
                );
            }
            if ((metrics.local_fast_total || 0) > 0) addChip(`本地无损 ${metrics.local_fast_total}`);
            if ((metrics.tool_result_compacted_total || 0) > 0) addChip(`工具输出瘦身 ${metrics.tool_result_compacted_total}`, 'tag tag-roi');
            const totalCache = (metrics.cache_hit_total || 0) + (metrics.cache_miss_total || 0);
            if (totalCache > 0) {
                const hitPct = Math.round(((metrics.cache_hit_total || 0) / totalCache) * 100);
                addChip(`缓存命中 ${metrics.cache_hit_total || 0}/${totalCache} (${hitPct}%)`);
            }
            if ((metrics.cache_prefix_protected_total || 0) > 0) addChip(`前缀保护 ${metrics.cache_prefix_protected_total}`);
            addChip(`直通 ${metrics.passthrough_total || 0}`);
            if (metrics.validation_rejected_total) addChip(`校验拦截 ${metrics.validation_rejected_total}`);
            if (metrics.bypass_total) addChip(`旁路 ${metrics.bypass_total}`);
            if (metrics.oversize_total) addChip(`大包透传 ${metrics.oversize_total}`);
            if (metrics.budget_timeout_total) addChip(`预算回退 ${metrics.budget_timeout_total}`);
            if (metrics.upstream_error_total) addChip(`上游异常 ${metrics.upstream_error_total}`);
        }
        if (roi && ((roi.compiler_calls || 0) > 0 || (roi.adopted_saved_tokens || 0) > 0 || (roi.upstream_cached_tokens || 0) > 0 || roi.pricing_configured)) {
            addChip(`编译消耗 ${roi.compiler_total_tokens || 0} tok (${roi.compiler_calls || 0} 次)`);
            const netSaved = roi.net_saved_tokens || 0;
            addChip(
                `净省 ${netSaved >= 0 ? '+' : ''}${netSaved} tok${roi.break_even_reached ? ' · 已回本' : ''}`,
                netSaved >= 0 ? 'tag tag-roi' : 'tag tag-dryrun'
            );
            if ((roi.upstream_cached_tokens || 0) > 0) addChip(`上游缓存命中 ${roi.upstream_cached_tokens} tok`, 'tag tag-roi');
            if (roi.pricing_configured) {
                const netUSD = Number(roi.net_saved_usd || 0);
                const sign = netUSD >= 0 ? '+' : '-';
                const absUSD = Math.abs(netUSD).toFixed(4);
                const compCost = Number(roi.compiler_cost_usd || 0);
                let multText = '';
                if (typeof roi.roi_multiple === 'number' && Number.isFinite(roi.roi_multiple)) {
                    multText = ` (${roi.roi_multiple.toFixed(2)}x)`;
                } else if (compCost === 0 && netUSD > 0) {
                    multText = ' (free)';
                }
                const chip = document.createElement('span');
                chip.className = netUSD >= 0 ? 'tag tag-roi' : 'tag tag-dryrun';
                chip.textContent = `估算净省 ${sign}$${absUSD}${multText}`;
                if (roi.pricing_disclaimer) chip.title = roi.pricing_disclaimer;
                bar.appendChild(chip);
                const cacheUSD = Number(roi.upstream_cache_saved_usd || 0);
                if (cacheUSD > 0) {
                    addChip(`上游缓存折扣 $${cacheUSD.toFixed(4)}`, 'tag tag-roi');
                }
            }
        }
        if (bd && bd.by_role) {
            const roleParts = [];
            for (const roleName of ['system', 'tools', 'tool_result', 'user']) {
                const item = bd.by_role[roleName];
                if (item && (item.saved_tokens || 0) > 0) {
                    roleParts.push(`${roleName} -${item.saved_tokens}`);
                }
            }
            if (roleParts.length) {
                addChip(`角色节省: ${roleParts.join(' · ')}`, 'tag tag-roi');
            }
        }
        if (speed) {
            if (speed.dry_run) addChip('Dry-Run 开', 'tag tag-dryrun');
            addChip(`编译预算 ${speed.compile_budget || 'off'}`);
            addChip(`异步预热 ${speed.async_warmup ? '开(user≥' + (speed.warmup_user_min_hits ?? 1) + ')' : '关'}`);
            if (speed.local_fast_path) addChip('本地快路径(<1ms)');
            if (speed.compress_tool_results) {
                addChip('工具输出瘦身(<1ms)');
                if (typeof speed.tool_result_keep_recent === 'number') {
                    addChip(`保留最近 ${speed.tool_result_keep_recent} 轮`);
                }
            }
            if (Array.isArray(speed.default_domains) && speed.default_domains.length > 0) {
                addChip(`默认领域 ${speed.default_domains.join(',')}`);
            }
            if (speed.skip_cache_control) addChip('保护 cache_control');
        }
        bar.classList.remove('hidden');
    }

    function neutralizeCSVFormula(str) {
        if (!str) return str;
        // Preserve plain numeric literals (including negative numbers) while
        // neutralizing spreadsheet formula prefixes (=, +, -, @, |, % and fullwidth
        // equivalents) even after leading Unicode whitespace, BOM, or control chars.
        if (/^-?\d+(?:\.\d+)?$/.test(str)) return str;
        const trimmedLeading = str.replace(/^[\uFEFF\u200B-\u200D\x00-\x20\s]+/, '');
        if (/^[=+\-@|%＝＋－＠｜％]/.test(trimmedLeading) || /^[\t\r\uFEFF]/.test(str)) {
            return `'${str}`;
        }
        return str;
    }

    function escapeCSVCell(val) {
        const str = neutralizeCSVFormula(String(val ?? ''));
        if (/[",\r\n]/.test(str)) return `"${str.replace(/"/g, '""')}"`;
        return str;
    }

    function buildProxySessionExport(format) {
        const safeLogs = (latestProxyLogs || []).map(item => ({
            id: item.id || '',
            timestamp: item.timestamp || '',
            protocol: item.protocol || '',
            dialect: item.dialect || '',
            role: redactDiagnosticText(item.role || ''),
            decision: item.decision || '',
            elapsed_ms: Number.isFinite(item.elapsed_ms) ? item.elapsed_ms : null,
            strategy: item.strategy || '',
            cache_hit: Boolean(item.cache_hit),
            redacted: Boolean(item.redacted),
            ratio: item.ratio || '',
            validation_method: item.validation_method || '',
            reason: redactDiagnosticText(item.reason || ''),
            original: redactDiagnosticText(item.original || ''),
            compiled: redactDiagnosticText(item.compiled || '')
        }));
        const stamp = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
        if (format === 'csv') {
            const cols = ['id', 'timestamp', 'protocol', 'role', 'decision', 'elapsed_ms', 'strategy', 'cache_hit', 'redacted', 'ratio', 'validation_method', 'reason', 'original', 'compiled'];
            const rows = [cols.join(',')];
            for (const item of safeLogs) {
                rows.push(cols.map(c => escapeCSVCell(item[c])).join(','));
            }
            return {
                filename: `babel-proxy-session-${stamp}.csv`,
                mimeType: 'text/csv;charset=utf-8',
                count: safeLogs.length,
                content: rows.join('\n')
            };
        }
        return {
            filename: `babel-proxy-session-${stamp}.json`,
            mimeType: 'application/json;charset=utf-8',
            count: safeLogs.length,
            content: JSON.stringify({
                exported_at: new Date().toISOString(),
                policy: latestProxySpeed || {},
                metrics: latestProxyMetrics || {},
                roi: latestProxyROI || {},
                breakdown: latestProxyBreakdown || {},
                logs: safeLogs
            }, null, 2)
        };
    }

    function exportProxySession(format) {
        const hint = document.getElementById('policySaveHint');
        const payload = buildProxySessionExport(format === 'csv' ? 'csv' : 'json');
        try {
            const blob = new Blob([payload.content], { type: payload.mimeType });
            const url = URL.createObjectURL(blob);
            const a = document.createElement('a');
            a.href = url;
            a.download = payload.filename;
            document.body?.appendChild?.(a);
            a.click?.();
            a.remove?.();
            setTimeout(() => URL.revokeObjectURL(url), 1000);
            if (hint) {
                hint.style.color = 'var(--emerald-light)';
                hint.textContent = `已导出 ${payload.count} 条脱敏代理记录 (${payload.filename})`;
            }
        } catch (e) {
            if (hint) {
                hint.style.color = 'var(--rose)';
                hint.textContent = `导出会话失败：${e.message || '浏览器不支持'}`;
            }
        }
    }

    function renderFilteredProxyLogs() {
        const container = document.getElementById('logsContainer');
        if (!container) return;

        const total = latestProxyLogs.length;
        const countEl = document.getElementById('proxyFilterCount');

        if (!total) {
            if (countEl) countEl.textContent = '';
            if (container.dataset.view === 'guide' && proxyGuideInstances.has('empty')) {
                updateProxyGuideStatus();
                return;
            }
            container.innerHTML = '';
            const emptyCard = document.createElement('div');
            emptyCard.className = 'glass-card empty-state';
            const lead = document.createElement('div');
            lead.style.marginBottom = '16px';
            lead.textContent = '还没有收到代理请求。按下面 3 步接入任意客户端，第一条请求到达后这里会显示每条的压缩记录。';
            emptyCard.appendChild(lead);
            const guideBox = document.createElement('div');
            renderProxyGuide(guideBox, 'empty');
            emptyCard.appendChild(guideBox);
            container.appendChild(emptyCard);
            container.dataset.view = 'guide';
            return;
        }

        container.innerHTML = '';
        container.dataset.view = 'logs';
        proxyGuideInstances.delete('empty');

        const query = (document.getElementById('proxyLogSearchInput')?.value || '').trim().toLowerCase();
        const filtered = latestProxyLogs.filter(item => {
            if (proxyLogFilter === 'adopted' && item.decision !== 'adopted') return false;
            if (proxyLogFilter === 'local_fast' && item.decision !== 'local_fast') return false;
            if (proxyLogFilter === 'dry_run' && item.decision !== 'dry_run_would_adopt') return false;
            if (proxyLogFilter === 'kept_original' && item.decision !== 'kept_original') return false;
            if (proxyLogFilter === 'system_tools') {
                const role = item.role || '';
                if (role !== 'system' && role !== 'developer' && !role.startsWith('tool:')) return false;
            }
            if (query) {
                const hay = [item.role, item.decision, item.reason, item.original, item.compiled, item.protocol]
                    .filter(Boolean).join('\n').toLowerCase();
                if (!hay.includes(query)) return false;
            }
            return true;
        });

        if (countEl) {
            countEl.textContent = filtered.length === total ? `共 ${total} 条` : `显示 ${filtered.length} / ${total} 条`;
        }

        if (!filtered.length) {
            const emptyCard = document.createElement('div');
            emptyCard.className = 'glass-card empty-state';
            emptyCard.textContent = '没有符合当前筛选或搜索条件的代理记录。';
            container.appendChild(emptyCard);
            return;
        }

        filtered.forEach(item => {
            const card = document.createElement('div');
            card.className = 'glass-card log-card';

            const isTool = (item.role || '').startsWith('tool:');
            const roleClass = isTool ? 'tag tag-tool' : 'tag tag-role';
            const header = document.createElement('div');
            header.className = 'log-card-header';
            const tags = document.createElement('div');
            tags.className = 'log-tags';
            function addTag(text, className) {
                const tag = document.createElement('span');
                tag.className = className;
                tag.textContent = text;
                tags.appendChild(tag);
                return tag;
            }
            addTag(`[${item.timestamp || ''}]`, '');
            const protoLabel = item.protocol === 'anthropic' ? 'ANTHROPIC' : item.protocol === 'gemini' ? 'GEMINI' : 'OPENAI';
            const protoClass = item.protocol === 'anthropic' ? 'tag tag-anthropic' : item.protocol === 'gemini' ? 'tag tag-dialect' : 'tag tag-openai';
            addTag(protoLabel, protoClass);
            if (item.dialect) addTag(item.dialect, 'tag tag-dialect');
            if (Array.isArray(item.domains) && item.domains.length) addTag(`领域：${item.domains.join(' · ')}`, 'tag tag-dialect');
            addTag(item.role || '', roleClass);
            const adopted = item.decision === 'adopted';
            const localFast = item.decision === 'local_fast';
            const dryRunWouldAdopt = item.decision === 'dry_run_would_adopt';
            const keptOriginal = item.decision === 'kept_original';
            const upstreamError = item.decision === 'upstream_error';
            addTag(
                adopted ? '已采用候选' : localFast ? '本地无损压缩' : dryRunWouldAdopt ? 'Dry-Run 可省（原样转发）' : upstreamError ? '上游错误（未计入）' : keptOriginal ? '已保留原文' : '决策未提供',
                (adopted || localFast) ? 'tag tag-dialect' : dryRunWouldAdopt ? 'tag tag-dryrun' : upstreamError ? 'tag tag-redact' : 'tag tag-role'
            );
            const measurement = formatProxyMeasurement(item);
            if (measurement) addTag(measurement, 'tag tag-estimated');
            const validationLabel = { blind_read: '盲读对照', llm_compare: '模型对照', local_checks: '本地检查', local_fast: '本地快路径', cached: '缓存校验', none: '未执行校验' }[item.validation_method];
            if (validationLabel) addTag(`校验方式：${validationLabel}`, 'tag tag-role');
            const usage = formatProxyUsage(item);
            if (usage) {
                addTag(usage, 'tag tag-billing').title = '整次请求的实际用量与所检查文本的估算范围不同，不能据此计算实际节省；同一请求的 usage 可能显示在多条记录中，请勿相加。';
            }
            if (item.cache_hit) addTag('CACHE HIT', 'cache-pill');
            const effectiveElapsed = Number.isFinite(item.elapsed_ms) && item.elapsed_ms >= 0
                ? item.elapsed_ms
                : (['local_fast', 'cached'].includes(item.strategy) || item.decision === 'local_fast') ? 0 : null;
            if (effectiveElapsed !== null) {
                addTag(`耗时 ${effectiveElapsed}ms`, effectiveElapsed <= 2000 ? 'tag tag-roi' : 'tag tag-dryrun');
            }
            if (item.redacted) addTag('已脱敏', 'tag tag-redact');
            header.appendChild(tags);

            const actions = document.createElement('div');
            actions.className = 'log-header-actions';
            const diagBtn = document.createElement('button');
            diagBtn.type = 'button';
            diagBtn.className = 'btn';
            diagBtn.textContent = '复制脱敏诊断';
            diagBtn.onclick = () => copyProxyDiagnostic(item, diagBtn);
            actions.appendChild(diagBtn);

            const id = document.createElement('span');
            id.style.color = 'var(--text-muted)';
            id.textContent = `#${item.id || ''}`;
            actions.appendChild(id);
            header.appendChild(actions);

            const reason = document.createElement('div');
            reason.className = 'log-reason';
            reason.textContent = item.reason || '后端未提供本次处理原因。';

            const grid = document.createElement('div');
            grid.className = 'log-diff';

            const left = document.createElement('div');
            left.className = 'log-col';
            const leftHead = document.createElement('div');
            leftHead.className = 'log-col-head';
            leftHead.textContent = '原文';
            const leftBody = document.createElement('pre');
            leftBody.className = 'log-col-body';
            leftBody.textContent = item.original || '';
            left.appendChild(leftHead);
            left.appendChild(leftBody);

            const right = document.createElement('div');
            right.className = 'log-col';
            const rightHeader = adopted
                ? '实际发送：候选'
                : localFast
                    ? '实际发送：本地无损压缩'
                    : dryRunWouldAdopt
                        ? 'Dry-Run 候选（实际已原样转发）'
                        : keptOriginal
                            ? '实际发送：原文'
                            : '记录文本（决策未提供）';
            const rightHead = document.createElement('div');
            rightHead.className = 'log-col-head';
            rightHead.textContent = rightHeader;
            const rightBody = document.createElement('pre');
            rightBody.className = 'log-col-body';
            rightBody.textContent = item.compiled || '';
            right.appendChild(rightHead);
            right.appendChild(rightBody);

            grid.appendChild(left);
            grid.appendChild(right);
            card.appendChild(header);
            card.appendChild(reason);
            card.appendChild(grid);
            container.appendChild(card);
        });
    }

    async function loadLogs() {
        try {
            const payload = await fetchJSON('/api/logs');
            const logs = Array.isArray(payload) ? payload : (payload.logs || []);
            if (typeof payload.redact_enabled === 'boolean') {
                document.getElementById('redactCheck').checked = payload.redact_enabled;
            }
            if (payload.circuit) renderCircuitStatus(payload.circuit);
            renderProxyPolicy(payload.proxy_speed);
            renderProxyMetrics(payload.metrics, payload.proxy_speed, payload.roi, payload.breakdown);
            updateStatusBar({
                online: true,
                requests: Number(payload.metrics?.requests_total) || 0,
                circuit: payload.circuit?.state || 'CLOSED'
            });
            document.getElementById('logsError').classList.add('hidden');

            const badge = document.getElementById('logCountBadge');
            if (logs.length > 0) {
                badge.textContent = logs.length;
                badge.classList.remove('hidden');
            } else {
                badge.classList.add('hidden');
            }

            latestProxySetup = payload.setup || null;
            latestProxyBreakdown = payload.breakdown || null;
            latestProxyLogs = logs;
            renderFilteredProxyLogs();
            updateProxyGuideStatus();
        } catch (e) {
            const box = document.getElementById('logsError');
            box.textContent = `代理记录刷新失败：${e.message || '请求异常'}。当前记录可能过期。`;
            box.classList.remove('hidden');
        }
    }

    async function clearLogs() {
        try {
            await fetchJSON('/api/logs', { method: 'DELETE', headers: { 'Content-Type': 'application/json' } });
            await loadLogs();
        } catch (e) {
            const box = document.getElementById('logsError');
            box.textContent = `清空代理记录失败：${e.message || '请求异常'}`;
            box.classList.remove('hidden');
        }
    }

