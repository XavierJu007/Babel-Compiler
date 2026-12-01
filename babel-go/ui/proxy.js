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

    function getProxyQuickstartRecipes() {
        const origin = (typeof window !== 'undefined' && window.location && window.location.origin) ? window.location.origin : 'http://127.0.0.1:8080';
        return [
            {
                title: '1. Claude Code（Anthropic 协议）',
                note: '先在模型设置填写最终上游（upstream_url，例如 https://api.anthropic.com），再在终端运行：',
                code: `export ANTHROPIC_BASE_URL="${origin}"\nclaude`
            },
            {
                title: '2. Codex CLI / OpenAI SDK',
                note: '指向本地 OpenAI 代理前缀（支持 /v1/chat/completions 与 /v1/responses）：',
                code: `export OPENAI_BASE_URL="${origin}/v1"\ncodex`
            },
            {
                title: '3. Ollama 本地零编译成本',
                note: '在右上角「模型设置」用本地小模型充当编译/校验器（上游仍可填云端昂贵模型）：',
                code: `BaseURL: http://127.0.0.1:11434/v1/chat/completions\nAPI Key: ollama\nModel:   qwen2.5:7b`
            },
            {
                title: '4. Cursor / Cline / Cherry Studio',
                note: '在客户端把 OpenAI / Anthropic Base URL 改到本地代理；若客户端带浏览器 Origin 需配置：',
                code: `BABEL_PROXY_ALLOWED_ORIGINS="http://localhost:3000" ./babel\n# 客户端 Base URL: ${origin}/v1`
            },
            {
                title: '5. babel wrap 一键托管 / Gemini CLI',
                note: '一条命令自动注入 OPENAI / ANTHROPIC / GOOGLE_GEMINI_BASE_URL 并复用或拉起代理：',
                code: `babel wrap -- claude\nbabel wrap -- gemini\n# 手动配置 Gemini:\nexport GOOGLE_GEMINI_BASE_URL="${origin}"`
            }
        ];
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

    function renderQuickstartCards(container) {
        if (!container) return;
        container.innerHTML = '';

        const header = document.createElement('div');
        header.className = 'quickstart-title-row';
        const title = document.createElement('strong');
        title.style.color = 'var(--accent-light)';
        title.textContent = '60 秒接入配方（可先开启上方 Dry-Run 观察模式，零风险测算实际省钱比）';
        header.appendChild(title);
        container.appendChild(header);

        const grid = document.createElement('div');
        grid.className = 'quickstart-grid';
        for (const recipe of getProxyQuickstartRecipes()) {
            const card = document.createElement('div');
            card.className = 'quickstart-card';

            const head = document.createElement('div');
            head.className = 'quickstart-card-head';
            const cardTitle = document.createElement('span');
            cardTitle.className = 'quickstart-card-title';
            cardTitle.textContent = recipe.title;
            const copyBtn = document.createElement('button');
            copyBtn.type = 'button';
            copyBtn.className = 'btn';
            copyBtn.textContent = '复制';
            copyBtn.onclick = () => copyTextWithFeedback(recipe.code, copyBtn, '复制');
            head.appendChild(cardTitle);
            head.appendChild(copyBtn);

            const note = document.createElement('div');
            note.className = 'quickstart-card-note';
            note.textContent = recipe.note;

            const pre = document.createElement('pre');
            pre.className = 'quickstart-code';
            pre.textContent = recipe.code;

            card.appendChild(head);
            card.appendChild(note);
            card.appendChild(pre);
            grid.appendChild(card);
        }
        container.appendChild(grid);
    }

    function toggleQuickstartPanel(force) {
        const panel = document.getElementById('proxyQuickstartPanel');
        const btn = document.getElementById('quickstartToggleBtn');
        if (!panel) return;
        const willOpen = force !== undefined ? Boolean(force) : panel.classList.contains('hidden');
        if (willOpen) {
            renderQuickstartCards(panel);
            panel.classList.remove('hidden');
            if (btn) btn.textContent = '收起接入指南';
        } else {
            panel.classList.add('hidden');
            if (btn) btn.textContent = '60 秒接入指南';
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
        container.innerHTML = '';

        const total = latestProxyLogs.length;
        const countEl = document.getElementById('proxyFilterCount');

        if (!total) {
            if (countEl) countEl.textContent = '';
            const emptyCard = document.createElement('div');
            emptyCard.className = 'glass-card empty-state';
            const lead = document.createElement('div');
            lead.style.marginBottom = '16px';
            lead.textContent = '暂无代理拦截记录。复制下方任一客户端接入命令启动流量（怕影响业务可先打开上方「Dry-Run 观察模式」零风险试用）：';
            emptyCard.appendChild(lead);
            const quickstartBox = document.createElement('div');
            renderQuickstartCards(quickstartBox);
            emptyCard.appendChild(quickstartBox);
            container.appendChild(emptyCard);
            return;
        }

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
            document.getElementById('logsError').classList.add('hidden');

            const badge = document.getElementById('logCountBadge');
            if (logs.length > 0) {
                badge.textContent = logs.length;
                badge.classList.remove('hidden');
            } else {
                badge.classList.add('hidden');
            }

            latestProxyLogs = logs;
            renderFilteredProxyLogs();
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

