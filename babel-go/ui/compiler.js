// ==================== 6. 后端校验结果与计量来源 ====================
    function normalizeValidation(validation) {
        const invalid = () => ({ status: 'error', method: 'none', policy_version: 'semantic-gate-v2',
            issues: ['无法识别后端校验结果，请重新编译。'], stages: [] });
        if (!validation || typeof validation !== 'object') {
            return { status: 'not_run', method: 'none', policy_version: 'semantic-gate-v2',
                issues: ['后端未提供本次校验结果。'], stages: [] };
        }
        const statuses = ['not_run', 'passed', 'failed', 'error'];
        const methods = ['none', 'local_checks', 'local_fast', 'llm_compare', 'blind_read'];
        const stages = validation.stages === undefined ? [] : validation.stages;
        const stagesValid = Array.isArray(stages) && stages.every(stage => stage &&
            ['local_checks', 'reader', 'comparator'].includes(stage.name) &&
            ['not_run', 'completed', 'passed', 'failed', 'error'].includes(stage.status) &&
            typeof stage.policy_version === 'string' && Array.isArray(stage.issues) &&
            stage.issues.every(issue => typeof issue === 'string') &&
            (stage.model === undefined || typeof stage.model === 'string')) &&
            new Set(stages.map(stage => stage.name)).size === stages.length;
        const valid = statuses.includes(validation.status) && methods.includes(validation.method) &&
            validation.policy_version === (validation.method === 'blind_read' ? 'semantic-blind-v1' : 'semantic-gate-v2') &&
            stagesValid && Array.isArray(validation.issues) &&
            validation.issues.every(issue => typeof issue === 'string') &&
            !(validation.status === 'passed' && (validation.method === 'none' || validation.issues.length > 0));
        if (!valid) return invalid();
        if (validation.status === 'passed' && stages.some(stage =>
            ['failed', 'error'].includes(stage.status) || stage.issues.length > 0)) return invalid();
        if (validation.status === 'passed' && validation.method === 'blind_read') {
            const requiredStages = [
                { name: 'local_checks', status: 'completed', policy_version: 'semantic-gate-v2' },
                { name: 'reader', status: 'completed', policy_version: 'blind-reader-v1' },
                { name: 'comparator', status: 'passed', policy_version: 'blind-comparator-v1' }
            ];
            if (stages.length !== requiredStages.length || requiredStages.some(required => {
                const stage = stages.find(item => item.name === required.name);
                return !stage || stage.status !== required.status || stage.policy_version !== required.policy_version;
            })) return invalid();
        }
        return { ...validation, stages };
    }

    function renderValidation(validation, detail = '') {
        const result = normalizeValidation(validation);
        const box = document.getElementById('invariantCapsules');
        box.replaceChildren();
        box.dataset.validationStatus = result.status;
        const title = document.createElement('span');
        title.style.color = 'var(--text-secondary)';
        title.style.fontWeight = '600';
        title.textContent = '后端校验:';
        box.appendChild(title);
        const methodLabel = { none: '未执行', local_checks: '本地检查', local_fast: '本地快路径', llm_compare: '模型对照', blind_read: '独立盲读对照' }[result.method];
        const labels = { not_run: '未校验', passed: `${methodLabel}通过`, failed: '校验未通过', error: '校验异常' };
        const pill = document.createElement('span');
        pill.className = result.status === 'passed' ? 'inv-pill-ok' :
            ['failed', 'error'].includes(result.status) ? 'inv-pill-fail' : 'inv-pill-neutral';
        pill.textContent = labels[result.status];
        box.appendChild(pill);
        box.classList.remove('hidden');

        const explanations = {
            not_run: '本次候选未完成校验，不能据此判断约束是否完整保留。',
            passed: result.method === 'local_checks' ? '仅通过已实现的本地检查项，尚未完成模型对照。' :
                result.method === 'local_fast' ? '已由本地确定性规则/短文本策略快速放行（<1ms），零模型往返且字面约束完整保留。' :
                result.method === 'blind_read' ? '阅读器只根据候选提取理解，随后与原文对照通过；这不保证任意模型都能正确理解。' :
                '本次模型对照未发现问题；这不是完整语义保留或跨模型可读性的证明。',
            failed: '后端检测到缺失、冲突或歧义；本次候选未通过。',
            error: '本次校验或请求未能正常完成，不能判定为通过。'
        };
        const auditBox = document.getElementById('auditBox');
        auditBox.className = `audit-bar is-${result.status}`;
        auditBox.textContent = [explanations[result.status], ...result.issues, detail].filter(Boolean).join('\n');
        const stageNames = { local_checks: '本地检查', reader: '独立阅读器', comparator: '原文对照' };
        const stageStatuses = { not_run: '未执行', completed: '已完成', passed: '通过', failed: '未通过', error: '异常' };
        (result.stages || []).forEach(stage => {
            const line = document.createElement('div');
            const timing = Number.isFinite(stage.duration_ms) ? ` · ${stage.duration_ms} ms` : '';
            line.textContent = `${stageNames[stage.name]}：${stageStatuses[stage.status]}${stage.model ? ` · ${stage.model}` : ''}${timing}`;
            auditBox.appendChild(line);
            if (stage.issues.length || stage.reading) {
                const details = document.createElement('details');
                const summary = document.createElement('summary');
                summary.textContent = `${stageNames[stage.name]}明细 · ${stage.policy_version}`;
                const pre = document.createElement('pre');
                pre.style.whiteSpace = 'pre-wrap';
                pre.textContent = [stage.issues.join('\n'), stage.reading ? JSON.stringify(stage.reading, null, 2) : ''].filter(Boolean).join('\n');
                details.appendChild(summary);
                details.appendChild(pre);
                auditBox.appendChild(details);
            }
        });
    }

    let copyResultSequence = 0;
    let compileRequestSequence = 0;
    let lastCompileContext = null;
    let compileContextRevision = 0;
    let activeCompileAbort = null;
    let compileTimerHandle = null;
    let compileStartedAt = 0;
    let compileCurrentStage = '编译中';
    const COMPILE_HISTORY_KEY = 'babel_compile_history_v1';
    const COMPILE_HISTORY_LIMIT = 15;

    function stopCompileTimer() {
        if (compileTimerHandle !== null && typeof clearInterval === 'function') {
            clearInterval(compileTimerHandle);
        }
        compileTimerHandle = null;
    }

    function updateCompileProgressDisplay() {
        const sec = Math.max(0, (Date.now() - compileStartedAt) / 1000).toFixed(1);
        const textEl = document.getElementById('compileProgressText');
        const timerEl = document.getElementById('compileTimerText');
        const stopBtn = document.getElementById('stopBtn');
        if (textEl) textEl.textContent = `${compileCurrentStage}...`;
        if (timerEl) timerEl.textContent = `${sec}s`;
        if (stopBtn && !stopBtn.classList.contains('hidden')) {
            stopBtn.textContent = `停止 (${sec}s)`;
        }
    }

    function cancelCompile() {
        compileRequestSequence++;
        if (activeCompileAbort) {
            try { activeCompileAbort.abort(); } catch (e) {}
            activeCompileAbort = null;
        }
        stopCompileTimer();
        const btn = document.getElementById('runBtn');
        const forceBtn = document.getElementById('forceBtn');
        const stopBtn = document.getElementById('stopBtn');
        const progressBar = document.getElementById('compileProgressBar');
        if (btn) {
            btn.textContent = '编译';
            btn.disabled = false;
        }
        if (forceBtn) forceBtn.disabled = false;
        if (stopBtn) {
            stopBtn.textContent = '停止';
            stopBtn.classList.add('hidden');
        }
        if (progressBar) progressBar.classList.add('hidden');
        renderValidation({
            status: 'not_run',
            method: 'none',
            policy_version: 'semantic-gate-v2',
            issues: ['已手动停止本次编译。']
        });
    }

    function estimateTokensQuick(text) {
        if (!text) return 0;
        let nonAscii = 0;
        for (const ch of text) {
            if (ch.charCodeAt(0) > 0x7f) nonAscii++;
        }
        const ascii = text.length - nonAscii;
        return Math.max(1, Math.ceil(nonAscii / 1.45 + ascii / 3.8));
    }

    function looksLikeNonProseClient(text) {
        const trimmed = text.trim();
        if (trimmed.length < 2) return false;
        if ((trimmed.startsWith('{') && trimmed.endsWith('}')) || (trimmed.startsWith('[') && trimmed.endsWith(']'))) {
            try {
                JSON.parse(trimmed);
                return true;
            } catch (e) {}
        }
        if ((trimmed.startsWith('```') && trimmed.endsWith('```') && trimmed.indexOf('```', 3) === trimmed.length - 3) ||
            (trimmed.startsWith('~~~') && trimmed.endsWith('~~~') && trimmed.indexOf('~~~', 3) === trimmed.length - 3)) {
            return true;
        }
        return false;
    }

    function predictCompileRoute(text, strategy = 'auto') {
        const trimmed = (text || '').trim();
        if (!trimmed) return { label: '', kind: '' };
        const runes = Array.from(trimmed).length;
        const estTok = estimateTokensQuick(text);
        if (strategy === 'local') {
            return { label: '预计：极速本地无损 (<1ms)', kind: 'is-fast' };
        }
        const isEnglishOnly = /[A-Za-z]/.test(trimmed) && !/[\u4e00-\u9fff\u3040-\u30ff\uac00-\ud7af]/.test(trimmed);
        const parallelThresh = isEnglishOnly ? 5000 : 2000;
        const sectionThresh = isEnglishOnly ? 2800 : 900;
        const hasSectionBoundary = /\r?\n\s*\r?\n|\r?\n(?:#{1,3}\s|[一二三四五六七八九十]+、|第[一二三四五六七八九十\d]+[章节部分])/.test(text);
        if (strategy === 'deep') {
            return (runes > parallelThresh || (runes > sectionThresh && hasSectionBoundary))
                ? { label: '预计：分段并行深度编译', kind: 'is-parallel' }
                : { label: '预计：单次深度编译', kind: 'is-llm' };
        }
        if (looksLikeNonProseClient(text)) {
            return { label: '预计：JSON/代码本地快路径 (<1ms)', kind: 'is-fast' };
        }
        if (runes < 180 || estTok < 80) {
            return { label: '预计：短文本直通/本地 (<1ms，防膨胀)', kind: 'is-fast' };
        }
        if (runes > parallelThresh || (runes > sectionThresh && hasSectionBoundary)) {
            return { label: '预计：分段并行编译', kind: 'is-parallel' };
        }
        return { label: '预计：单次语义编译', kind: 'is-llm' };
    }

    function updateRoutePreview() {
        const text = document.getElementById('rawInput')?.value || '';
        const strategy = document.getElementById('compileStrategy')?.value || 'auto';
        const badge = document.getElementById('routePreviewBadge');
        if (!badge) return;
        const route = predictCompileRoute(text, strategy);
        if (!route.label) {
            badge.textContent = '';
            badge.className = 'route-pill hidden';
            return;
        }
        badge.textContent = route.label;
        badge.className = `route-pill ${route.kind}`.trim();
    }

    function toggleOperatorBar(force) {
        const bar = document.getElementById('operatorBar');
        const btn = document.getElementById('toggleOperatorsBtn');
        if (!bar) return;
        const show = force !== undefined ? Boolean(force) : bar.classList.contains('hidden');
        bar.classList.toggle('hidden', !show);
        if (btn) btn.setAttribute('aria-expanded', String(show));
    }

    function readCompileHistory() {
        try {
            const parsed = JSON.parse(localStorage.getItem(COMPILE_HISTORY_KEY) || '[]');
            return Array.isArray(parsed) ? parsed : [];
        } catch (e) {
            return [];
        }
    }

    function renderCompileHistory() {
        const list = readCompileHistory();
        const btn = document.getElementById('historyToggleBtn');
        if (btn) btn.textContent = `历史 (${list.length})`;
        const box = document.getElementById('historyList');
        if (!box) return;
        box.innerHTML = '';
        if (!list.length) {
            const empty = document.createElement('div');
            empty.className = 'domain-note';
            empty.textContent = '暂无本地编译记录。每次编译成功后会自动保存在当前浏览器。';
            box.appendChild(empty);
            return;
        }
        list.forEach((entry, idx) => {
            const itemBtn = document.createElement('button');
            itemBtn.type = 'button';
            itemBtn.className = 'history-item';
            itemBtn.onclick = () => restoreCompileHistory(idx);

            const meta = document.createElement('div');
            meta.className = 'history-item-meta';
            const left = document.createElement('span');
            left.textContent = `${entry.ts || ''} · ${entry.strategy || 'auto'}`;
            const right = document.createElement('span');
            const ms = Number.isFinite(entry.elapsedMs) ? ` · ${entry.elapsedMs < 1000 ? `${entry.elapsedMs}ms` : `${(entry.elapsedMs / 1000).toFixed(1)}s`}` : '';
            right.textContent = `${entry.origTok ?? '?'}→${entry.compTok ?? '?'} tok${ms}`;
            meta.appendChild(left);
            meta.appendChild(right);

            const preview = document.createElement('div');
            preview.className = 'history-item-preview';
            preview.textContent = (entry.text || '').replace(/\s+/g, ' ').slice(0, 72);

            itemBtn.appendChild(meta);
            itemBtn.appendChild(preview);
            box.appendChild(itemBtn);
        });
    }

    function saveCompileHistory(entry) {
        if (!entry || !entry.text || !entry.compiled) return;
        const list = readCompileHistory().filter(item =>
            !(item.text === entry.text && item.compiled === entry.compiled && item.strategy === entry.strategy));
        list.unshift(entry);
        try {
            localStorage.setItem(COMPILE_HISTORY_KEY, JSON.stringify(list.slice(0, COMPILE_HISTORY_LIMIT)));
        } catch (e) {}
        renderCompileHistory();
    }

    let diffViewActive = false;

    function computeLineDiff(sourceText, compiledText) {
        const a = String(sourceText || '').split(/\r?\n/);
        const b = String(compiledText || '').split(/\r?\n/);
        const n = a.length;
        const m = b.length;
        if (n * m > 160000) {
            const ops = [];
            for (const line of a) ops.push({ type: 'del', text: line });
            for (const line of b) ops.push({ type: 'add', text: line });
            return { same: 0, del: n, add: m, srcLines: n, outLines: m, ops };
        }
        const width = m + 1;
        const dp = new Int32Array((n + 1) * width);
        for (let i = n - 1; i >= 0; i--) {
            const row = i * width;
            const nextRow = (i + 1) * width;
            for (let j = m - 1; j >= 0; j--) {
                if (a[i] === b[j]) {
                    dp[row + j] = 1 + dp[nextRow + j + 1];
                } else {
                    const down = dp[nextRow + j];
                    const right = dp[row + j + 1];
                    dp[row + j] = down >= right ? down : right;
                }
            }
        }
        const ops = [];
        let i = 0;
        let j = 0;
        let same = 0;
        let del = 0;
        let add = 0;
        while (i < n && j < m) {
            if (a[i] === b[j]) {
                ops.push({ type: 'same', text: a[i] });
                same++;
                i++;
                j++;
            } else if (dp[(i + 1) * width + j] >= dp[i * width + (j + 1)]) {
                ops.push({ type: 'del', text: a[i] });
                del++;
                i++;
            } else {
                ops.push({ type: 'add', text: b[j] });
                add++;
                j++;
            }
        }
        while (i < n) {
            ops.push({ type: 'del', text: a[i++] });
            del++;
        }
        while (j < m) {
            ops.push({ type: 'add', text: b[j++] });
            add++;
        }
        return { same, del, add, srcLines: n, outLines: m, ops };
    }

    function renderDiffView() {
        const view = document.getElementById('diffCompareView');
        const rawEl = document.getElementById('rawInput');
        const outEl = document.getElementById('dslOutput');
        if (!view || !rawEl || !outEl) return;
        view.textContent = '';
        if (!outEl.value) return;

        const diff = computeLineDiff(rawEl.value, outEl.value);
        const summary = document.createElement('div');
        summary.className = 'diff-summary';
        summary.textContent = `原文 ${diff.srcLines} 行 -> 编译 ${diff.outLines} 行 · 保留 ${diff.same} / 删减 ${diff.del} / 新增 ${diff.add}`;
        view.appendChild(summary);

        for (const op of diff.ops) {
            const row = document.createElement('div');
            row.className = `diff-line diff-line-${op.type}`;
            const prefix = document.createElement('span');
            prefix.className = 'diff-line-prefix';
            prefix.textContent = op.type === 'del' ? '- ' : op.type === 'add' ? '+ ' : '  ';
            const body = document.createElement('span');
            body.className = 'diff-line-text';
            body.textContent = op.text;
            row.appendChild(prefix);
            row.appendChild(body);
            view.appendChild(row);
        }
    }

    function toggleDiffView(force) {
        const view = document.getElementById('diffCompareView');
        const outEl = document.getElementById('dslOutput');
        const btn = document.getElementById('toggleDiffViewBtn');
        if (!view || !outEl || !btn) return;
        const next = force !== undefined ? Boolean(force) : !diffViewActive;
        if (next && !outEl.value) return;
        diffViewActive = next;
        if (diffViewActive) {
            renderDiffView();
            outEl.classList.add('hidden');
            view.classList.remove('hidden');
            btn.textContent = '返回文本';
            btn.setAttribute('aria-pressed', 'true');
        } else {
            view.classList.add('hidden');
            outEl.classList.remove('hidden');
            btn.textContent = '行对比';
            btn.setAttribute('aria-pressed', 'false');
        }
    }

    function restoreCompileHistory(index) {
        const list = readCompileHistory();
        const entry = list[index];
        if (!entry) return;
        document.getElementById('rawInput').value = entry.text || '';
        updateInputCount();
        document.getElementById('dslOutput').value = entry.compiled || '';
        document.getElementById('dslOutput').dataset.candidateStatus = entry.validationStatus || 'passed';
        const copyBtn = document.getElementById('copyBtn');
        copyBtn.disabled = !entry.compiled;
        copyBtn.textContent = '复制结果';
        const diffBtn = document.getElementById('toggleDiffViewBtn');
        if (diffBtn) diffBtn.classList.toggle('hidden', !entry.compiled);
        if (diffViewActive) {
            if (entry.compiled) renderDiffView();
            else toggleDiffView(false);
        }
        toggleHistoryPanel(false);
    }

    function clearCompileHistory() {
        try { localStorage.setItem(COMPILE_HISTORY_KEY, '[]'); } catch (e) {}
        renderCompileHistory();
    }

    function toggleHistoryPanel(force) {
        const panel = document.getElementById('historyPanel');
        const btn = document.getElementById('historyToggleBtn');
        if (!panel) return;
        const show = force !== undefined ? Boolean(force) : panel.classList.contains('hidden');
        if (show) renderCompileHistory();
        panel.classList.toggle('hidden', !show);
        if (btn) btn.setAttribute('aria-expanded', String(show));
    }

    function clearCompileInput() {
        document.getElementById('rawInput').value = '';
        hidePromptInsight();
        updateInputCount();
        resetCompileResult();
    }

    function hidePromptInsight() {
        const bar = document.getElementById('promptInsightBar');
        if (!bar) return;
        bar.textContent = '';
        bar.classList.add('hidden');
    }

    function applySuggestedDomains(names) {
        if (!Array.isArray(names) || !names.length) return;
        let changed = false;
        for (const name of names) {
            if (!name || name === 'common') continue;
            if (!domainPacks.some(p => p.name === name)) continue;
            if (!selectedDomains.has(name)) {
                selectedDomains.add(name);
                changed = true;
            }
        }
        renderDomainChoices();
        updateDomainSelectionHint();
        if (changed) invalidateCompileContext(false);
    }

    function renderPromptAnalysis(analysis) {
        const bar = document.getElementById('promptInsightBar');
        if (!bar || !analysis) return;
        bar.textContent = '';

        const makeChip = (text, cls = 'insight-chip') => {
            const span = document.createElement('span');
            span.className = cls;
            span.textContent = text;
            bar.appendChild(span);
        };

        const protPct = Number.isFinite(analysis.protected_ratio) ? (analysis.protected_ratio * 100).toFixed(0) : '0';
        const jsonPart = (analysis.json_tokens || 0) > 0
            ? ` · 含 JSON ${analysis.json_tokens} tok (${Math.round((analysis.json_ratio || 0) * 100)}%)`
            : '';
        makeChip(`${analysis.original_tokens ?? 0} tok [${analysis.measurement_encoding || 'estimate'}] · 语言 ${analysis.language || 'unknown'} · 保护字面量 ${protPct}% (${analysis.protected_tokens ?? 0} tok${jsonPart})`);

        if (analysis.local_fast_changed && (analysis.local_fast_saved_tokens || 0) > 0) {
            makeChip(`本地无损可省 ${analysis.local_fast_saved_tokens} tok (-${Number(analysis.local_fast_saved_pct || 0).toFixed(1)}%)`, 'insight-chip insight-chip-ok');
        }

        const strategyLabels = {
            passthrough: '原样直通 (<1ms)',
            local_fast: '本地无损 (<1ms)',
            llm_compile: '语义编译 (LLM)',
            llm_parallel: '并行编译 (LLM)'
        };
        const stratText = strategyLabels[analysis.recommended_strategy] || analysis.recommended_strategy || 'auto';
        const breakEven = analysis.estimated_break_even_turns > 0 ? ` · 约 ${analysis.estimated_break_even_turns} 轮回本` : ' · 零成本';
        makeChip(`建议: ${stratText}${breakEven}`, analysis.recommended_strategy === 'passthrough' ? 'insight-chip insight-chip-warn' : 'insight-chip insight-chip-ok');

        if (Array.isArray(analysis.suggested_domains)) {
            for (const dom of analysis.suggested_domains) {
                if (!dom || !dom.name) continue;
                const btn = document.createElement('button');
                btn.type = 'button';
                btn.className = 'insight-domain-btn';
                btn.textContent = `+ 启用领域: ${dom.name}${dom.label ? ` (${dom.label})` : ''}`;
                btn.onclick = () => applySuggestedDomains([dom.name]);
                bar.appendChild(btn);
            }
        }

        if (Array.isArray(analysis.reasons) && analysis.reasons.length) {
            const reasonDiv = document.createElement('div');
            reasonDiv.className = 'insight-reason';
            reasonDiv.textContent = analysis.reasons[0];
            bar.appendChild(reasonDiv);
        }
        bar.classList.remove('hidden');
    }

    async function runPromptAnalysis() {
        const rawEl = document.getElementById('rawInput');
        const btn = document.getElementById('analyzePromptBtn');
        const text = rawEl ? rawEl.value : '';
        if (!text.trim()) {
            hidePromptInsight();
            return;
        }
        const options = selectedCompileOptions();
        const profile = selectedCompileProfileName();
        if (btn) {
            btn.disabled = true;
            btn.textContent = '诊断中...';
        }
        try {
            const analysis = await fetchJSON('/api/analyze', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    text,
                    ...(options.token_encoding ? { token_encoding: options.token_encoding } : {}),
                    ...(profile ? { profile } : {})
                })
            });
            renderPromptAnalysis(analysis);
        } catch (err) {
            const bar = document.getElementById('promptInsightBar');
            if (bar) {
                bar.textContent = '';
                const msg = document.createElement('div');
                msg.className = 'insight-reason';
                msg.textContent = err?.message || '潜力诊断失败';
                bar.appendChild(msg);
                bar.classList.remove('hidden');
            }
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.textContent = '诊断';
            }
        }
    }

    async function pasteAndCompile() {
        if (!navigator.clipboard?.readText) {
            document.getElementById('rawInput').focus();
            return;
        }
        try {
            const text = await navigator.clipboard.readText();
            if (!text || !text.trim()) return;
            document.getElementById('rawInput').value = text;
            updateInputCount();
            await runCompile(false);
        } catch (e) {
            document.getElementById('rawInput').focus();
        }
    }

    function forceDeepCompile() {
        const sel = document.getElementById('compileStrategy');
        if (sel) sel.value = 'deep';
        updateCompileOptionsHint();
        return runCompile(true);
    }

    function currentCompileContext() {
        const profile = selectedCompileProfileName();
        const options = selectedCompileOptions();
        const domains = ['common', ...[...selectedDomains].sort()];
        return JSON.stringify({ profile, options, strict: document.getElementById('verifyCheck').checked,
            connection: serverConfig.profiles[profile] || null,
            reader: options.validation_mode === 'blind' ? serverConfig.profiles[options.effective_reader || profile] || null : null,
            domains: domains.map(name => [name, domainPacks.find(pack => pack.name === name) || null]),
            revision: compileContextRevision });
    }

    function invalidateCompileContext(force = false) {
        if (force) compileContextRevision++;
        if (lastCompileContext !== null && lastCompileContext !== currentCompileContext()) {
            markCompileInputChanged('编译方案、领域或校验设置已更改，请重新编译。');
        }
    }

    function compileRequestIsCurrent(text, context, sequence) {
        if (sequence !== compileRequestSequence) return false;
        if (document.getElementById('rawInput').value !== text) {
            markCompileInputChanged();
            return false;
        }
        if (currentCompileContext() !== context) {
            markCompileInputChanged('编译方案、领域或校验设置已更改，请重新编译。');
            return false;
        }
        return true;
    }

    function resetCompileResult() {
        copyResultSequence++;
        toggleDiffView(false);
        document.getElementById('dslOutput').value = '';
        delete document.getElementById('dslOutput').dataset.candidateStatus;
        const copyBtn = document.getElementById('copyBtn');
        copyBtn.disabled = true;
        copyBtn.textContent = '复制结果';
        for (const id of ['candidateBadge', 'statsBadge', 'latencySlaBadge', 'cacheBadge', 'invariantCapsules', 'auditBox', 'forceDeepBtn', 'toggleDiffViewBtn', 'diffCompareView', 'compileProgressBar']) {
            const el = document.getElementById(id);
            if (!el) continue;
            if (id === 'latencySlaBadge') el.className = 'sla-pill hidden';
            else el.classList.add('hidden');
            if (id !== 'cacheBadge' && id !== 'forceDeepBtn' && id !== 'toggleDiffViewBtn' && id !== 'compileProgressBar') el.textContent = '';
        }
        delete document.getElementById('invariantCapsules').dataset.validationStatus;
        document.getElementById('auditBox').className = 'audit-bar hidden';
    }

    function markCompileInputChanged(message = '原文已更改，请重新编译。') {
        resetCompileResult();
        renderValidation({ status: 'not_run', method: 'none', policy_version: 'semantic-gate-v2',
            issues: [message] });
    }

    function formatTokenMeasurement(stats) {
        if (!stats || !Number.isSafeInteger(stats.original_tokens) || stats.original_tokens < 0 ||
            !Number.isSafeInteger(stats.compiled_tokens) || stats.compiled_tokens < 0) {
            return { available: false, text: 'Token 未计量', title: '后端未提供有效的 Token 计量。' };
        }
        const original = stats.original_tokens;
        const compiled = stats.compiled_tokens;
        const estimated = stats.measurement_kind === 'estimated';
        const exact = stats.measurement_kind === 'exact' && stats.measurement_scope === 'text' &&
            ['cl100k_base', 'o200k_base'].includes(stats.measurement_encoding) &&
            stats.measurement_source === 'tiktoken-go/tokenizer' && typeof stats.measurement_version === 'string' &&
            stats.measurement_version.length > 0;
        const kind = estimated ? '估算' : exact ? `精确 [${stats.measurement_encoding}]` : '未确认计量来源';
        const scope = stats.measurement_scope === 'text' ? '文本' : '范围未确认';
        const change = original > 0 && (estimated || exact) ? `（${estimated ? '估算' : ''}${compiled <= original ? '减少' : '增加'} ${Math.abs((1 - compiled / original) * 100).toFixed(1)}%）` : '';
        const provenance = exact ? ` · ${stats.measurement_source} ${stats.measurement_version}` : '';
        return {
            available: estimated || exact,
            text: `${scope} Token ${kind} ${original}→${compiled}${change}${provenance}`,
            title: `范围：${stats.measurement_scope || '未提供'}；编码：${stats.measurement_encoding || '未提供'}；来源：${stats.measurement_source || '未提供'}；版本：${stats.measurement_version || '未提供'}。所选编码只计算文本本体，不代表模型整次请求的实际用量或账单节省。`
        };
    }

    function copyResultLabel() {
        const status = document.getElementById('dslOutput').dataset.candidateStatus;
        return status === 'failed' ? '复制未通过候选' :
            ['error', 'not_run'].includes(status) ? '复制未验收候选' : '复制结果';
    }

    function renderCompileCandidate(data, validation) {
        if (typeof data?.compiled !== 'string' || !data.compiled.trim()) return;
        const output = document.getElementById('dslOutput');
        output.value = data.compiled;
        output.dataset.candidateStatus = validation.status;
        const copyBtn = document.getElementById('copyBtn');
        copyBtn.disabled = false;
        copyBtn.textContent = copyResultLabel();
        const diffBtn = document.getElementById('toggleDiffViewBtn');
        if (diffBtn) diffBtn.classList.remove('hidden');
        if (diffViewActive) renderDiffView();

        const candidateBadge = document.getElementById('candidateBadge');
        candidateBadge.textContent = validation.status === 'failed' ? '未通过候选 · 仅供检查' : '未验收候选 · 仅供检查';
        candidateBadge.className = validation.status === 'passed' ? 'hidden' :
            ['failed', 'error'].includes(validation.status) ? 'inv-pill-fail' : 'stat-pill';

        const badge = document.getElementById('statsBadge');
        const measurement = formatTokenMeasurement(data.stats);
        if (measurement.available) {
            const strategyNames = {
                local_fast: '本地无损',
                passthrough: '短文本直通',
                llm_parallel: '并行编译',
                llm_compile: '语义编译'
            };
            const parts = [measurement.text];
            if (strategyNames[data.strategy]) parts.push(strategyNames[data.strategy]);
            if (Number.isFinite(data.elapsed_ms) && data.elapsed_ms >= 0) {
                parts.push(data.elapsed_ms < 1000 ? `${data.elapsed_ms}ms` : `${(data.elapsed_ms / 1000).toFixed(2)}s`);
            }
            badge.textContent = parts.join(' · ');
        } else {
            badge.textContent = '';
        }
        badge.title = measurement.available ? measurement.title : '';
        badge.classList.toggle('hidden', !measurement.available);
        const slaBadge = document.getElementById('latencySlaBadge');
        if (slaBadge) {
            if (Number.isFinite(data?.elapsed_ms) && data.elapsed_ms >= 0) {
                const withinSla = data.elapsed_ms <= 2000;
                slaBadge.className = 'sla-pill ' + (withinSla ? 'is-fast' : 'is-slow');
                slaBadge.textContent = withinSla ? '≤2s 达标' : '>2s 偏慢';
                slaBadge.title = withinSla ? '本次耗时满足 <=2s 目标' : '本次耗时超过 2s；建议在模型配置中开启 disable_thinking 或切换到 deepseek-flash / 开启自动策略';
            } else {
                slaBadge.className = 'sla-pill hidden';
                slaBadge.textContent = '';
                slaBadge.title = '';
            }
        }
        document.getElementById('cacheBadge').classList.toggle('hidden', data.cache_hit !== true);
    }

    function formatProxyMeasurement(item) {
        const match = typeof item.ratio === 'string' && item.ratio.match(/(\d+)→(\d+)/);
        if (!match) return '';
        const exact = item.measurement_kind === 'exact' && ['cl100k_base', 'o200k_base'].includes(item.measurement_encoding);
        const label = exact ? `文本精确 [${item.measurement_encoding}]` : item.measurement_kind === 'estimated' ? '文本估算' : '文本计量来源未确认';
        return `${label} ${match[1]}→${match[2]} tok`;
    }

    function formatProxyUsage(item) {
        if (!Number.isSafeInteger(item.real_prompt_tokens) || item.real_prompt_tokens <= 0) return '';
        let text = `上游实际输入 ${item.real_prompt_tokens} tok（整次请求）`;
        const estimate = typeof item.real_billing_ratio === 'string' &&
            item.real_billing_ratio.match(/(?:已检查)?文本估算\s*(\d+)→(\d+)\s*tok/);
        if (estimate) text += `；已检查文本估算 ${estimate[1]}→${estimate[2]} tok`;
        return text;
    }

    // ==================== 7. 编译与透明代理透视 ====================
    // 领域库与设置是侧栏中的独立页面；离开它们时回到最近一次的工作页。
    let lastWorkTab = 'compiler';

    function switchTab(tab) {
        const tabs = [
            ['compiler', 'viewCompiler', 'tabBtnCompiler'],
            ['proxy', 'viewProxy', 'tabBtnProxy'],
            ['insights', 'viewInsights', 'tabBtnInsights'],
            ['history', 'viewHistory', 'tabBtnHistory'],
            ['domains', 'domainModal', 'tabBtnDomains'],
            ['settings', 'configModal', 'tabBtnSettings']
        ];
        if (tab !== 'domains' && tab !== 'settings') lastWorkTab = tab;
        for (const [key, viewId, btnId] of tabs) {
            const active = tab === key;
            const viewEl = document.getElementById(viewId);
            const btnEl = document.getElementById(btnId);
            if (viewEl) viewEl.classList.toggle('hidden', !active);
            if (btnEl) {
                btnEl.classList.toggle('active', active);
                btnEl.setAttribute('aria-current', active ? 'page' : 'false');
            }
        }
        if (tab === 'proxy') loadLogs();
        if (tab === 'insights' && typeof loadSavingsInsights === 'function') {
            loadSavingsInsights();
            if (typeof ensureInsightsAutoRefresh === 'function') ensureInsightsAutoRefresh();
        }
        if (tab === 'history' && typeof loadAuditHistory === 'function') {
            loadAuditHistory();
        }
    }

    function updateInputCount() {
        const raw = document.getElementById('rawInput').value;
        const runes = Array.from(raw).length;
        const estTok = raw.trim() ? estimateTokensQuick(raw) : 0;
        document.getElementById('inputCharCount').textContent = `${runes} 字 · ~${estTok} tok`;
        if (!raw.trim()) hidePromptInsight();
        updateRoutePreview();
        if (document.getElementById('runBtn').disabled || document.getElementById('dslOutput').value ||
            document.getElementById('invariantCapsules').dataset.validationStatus !== undefined) {
            markCompileInputChanged();
        }
    }

    // 测试样本：刻意写成长篇业务 SOP，用于体现压缩比（数值阈值与否定约束密集）
    const DEMO_TEXT = `你是电商平台售后运营中心的执行助理，负责按本 SOP 处理订单退款、逆向物流与账务冲销，并在每一步留下可追溯的操作记录。工作目标是：在不损害商家与平台资金安全的前提下，把单笔退款的处理时长控制在 48 小时以内，同时保证库存、优惠券、积分与发票四类数据的一致性。

一、受理资格判定
1. 可自助受理：订单状态为「已支付未发货」，或「已签收未超过 7 天」且商品未拆封。
2. 需人工审批：已签收超过 7 天但未超过 15 天，需上传凭证并由售后主管审批；超过 15 天的订单不得直接退款，只能走特殊申诉通道并抄送财务。
3. 不可受理：虚拟商品已激活、定制类商品已进入生产、跨境订单已清关、赠品单独退换、以及参与「满 3 件 8 折」且已拆单的订单，均不支持自助退款。
4. 单笔退款金额不得超过实付金额；含运费的订单只退商品金额，运费仅在商家责任场景下可退，且需在备注中注明责任方。

二、金额分级与审批链
1. 单笔不超过 99 元：一线客服可直接处理，无需审批。
2. 99 元至 500 元：需主管审批，审批超时 2 小时自动升级至售后经理。
3. 500 元至 2000 元：需售后经理与财务双签，缺一不可。
4. 超过 2000 元：必须走线下复核会签，禁止线上直接放款。
5. 同一订单 30 天内退款申请不得超过 3 次；同一用户 24 小时内超过 5 笔申请，自动进入人工抽检队列，抽检比例不低于 20%。

三、执行流程
1. 锁定订单：写入审计日志，记录操作人、时间戳、退款原因码与来源渠道；锁定期间禁止并发修改金额，重复请求按幂等键去重，幂等窗口 300 秒。
2. 校验优惠与权益：按比例分摊优惠券、满减、积分抵扣与运费险，分摊结果保留 2 位小数，四舍五入不得造成退款总额超出实付金额；已过期的优惠券不返还，只返还仍在有效期内的部分。
3. 回滚库存：调用库存服务恢复可售数量；已拆封、已激活的权益类商品不回滚库存，只做作废标记；组合商品按子 SKU 分别回滚，任一子项失败则等待整单回滚成功后再重试 3 次，重试间隔 5 秒。
4. 发起退款：优先原路退回；渠道返回超时 30 秒即按「处理中」挂起，不得重复发起第二次退款请求；超过 2 小时仍为处理中的单据，转人工核对渠道流水。
5. 冲销账务：退款成功后 10 分钟内生成红字凭证，与支付流水、发票状态三方对账；发票已开具的订单需先作废发票再退款，作废失败则挂起并告警。
6. 通知用户：使用统一模板推送结果，模板中不包含完整手机号、银行卡号与身份证号，仅保留后 4 位；短信与站内信最多各发送 1 次，避免重复打扰。

四、异常与并发处理
1. 库存服务不可用时，先挂起退款并告警，不能跳过库存直接退款。
2. 支付渠道返回「余额不足」「账户异常」等终态错误时，不自动重试，直接转人工并记录渠道原始错误码。
3. 同一订单出现两个及以上并发退款请求时，只允许第一个通过锁校验，其余返回「处理中」，禁止并行扣减。
4. 对账发现金额差异超过 0.01 元时暂停自动流程，输出差异明细给财务，不允许自行调账。
5. 已知的系统限流阈值为每秒 20 次请求，超出后按指数退避重试，最长等待 120 秒，仍失败则转为异步队列。

五、记录与质检
1. 所有写操作保留操作前后的状态快照，字段包含订单号、退款单号、金额、状态、操作人、时间戳，保留期不少于 180 天。
2. 每日 09:00 生成前一日退款日报，统计受理量、通过率、平均处理时长、超时单量与差异单量；通过率低于 95% 或超时率高于 3% 时触发质检抽样。
3. 日报与工单中涉及用户的信息一律脱敏，截图需打码手机号、地址与订单号后 6 位；未经审批不得导出原始明细。
4. 质检结论分为「合规」「流程瑕疵」「资金风险」三档；判定为资金风险的样本必须 24 小时内复盘，并回溯同批次 50 单。

六、职责边界
1. 助理只执行本 SOP 内的操作，不修改商品价格、不调整店铺设置、不介入营销活动配置。
2. 遇到 SOP 未覆盖的场景，先挂起并登记「待确认」，不得自行推断规则后放款。
3. 单个用户的可识别信息仅在当前工单内使用，禁止跨工单检索、禁止批量导出、禁止转发至外部沟通工具。`;

    const DEMO_PRESETS = {
        sop: DEMO_TEXT,
        agent: `You are an autonomous coding agent operating on a production repository. Follow these constraints strictly:
1. Always inspect existing callers and tests before modifying any public function signature or HTTP route.
2. Never run destructive git commands such as git reset --hard, push --force, or branch deletion without explicit user confirmation.
3. Never commit secrets, API keys, JWT tokens, or database credentials; redact them immediately if spotted in logs.
4. Keep edits strictly scoped to files related to the task; do not reformat unrelated files or delete existing comments/docstrings.
5. After editing code, run the full unit test suite and linter, and report only exact observed output counts.`,
        json: `{
  "service": "order-refund-gateway",
  "version": "2.4.0",
  "limits": {
    "max_single_amount": 2000,
    "auto_approve_under": 99,
    "idempotency_ttl_seconds": 300,
    "max_retries_per_30d": 3
  },
  "required_headers": [
    "Authorization",
    "X-Request-Id",
    "X-Signature-256"
  ],
  "strict_invariants": [
    "never_delete_ledger",
    "never_refund_over_paid_amount"
  ]
}`,
        short: '禁止删除线上订单流水，单笔退款金额 >= 500 元必须经售后主管与财务双签审批。'
    };

    function fillDemoText(preset = 'sop') {
        const content = DEMO_PRESETS[preset] || DEMO_TEXT;
        const presetSel = document.getElementById('demoPresetSelect');
        if (presetSel && DEMO_PRESETS[preset]) presetSel.value = preset;
        document.getElementById('rawInput').value = content;
        updateInputCount();
    }

    async function fetchCompileStream(url, options = {}, callbacks = {}) {
        const reqOptions = { ...options };
        if (typeof withBabelAuthHeaders === 'function') {
            const headers = withBabelAuthHeaders(reqOptions.headers);
            if (headers !== undefined) reqOptions.headers = headers;
        }
        const res = await fetch(url, reqOptions);
        const contentType = res.headers && typeof res.headers.get === 'function'
            ? (res.headers.get('content-type') || '')
            : '';
        const canStream = res.ok && res.body && typeof res.body.getReader === 'function' &&
            contentType.includes('text/event-stream');
        if (!canStream) {
            const rawText = await res.text();
            let data;
            try {
                data = JSON.parse(rawText);
            } catch (e) {
                const preview = rawText.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim().slice(0, 120);
                const error = new Error(`HTTP ${res.status}：响应不是有效 JSON。\n响应摘要: ${preview}`);
                error.status = res.status;
                if (typeof isAPIAuthFailure === 'function' && isAPIAuthFailure(res.status, null, url)) {
                    error.authRequired = true;
                    if (typeof showAuthBanner === 'function') showAuthBanner(error.message);
                }
                throw error;
            }
            if (!res.ok) {
                const error = new Error(typeof data?.detail === 'string' ? data.detail : `请求失败 (HTTP ${res.status})`);
                error.status = res.status;
                error.validation = data?.validation;
                error.data = data;
                if (typeof isAPIAuthFailure === 'function' && isAPIAuthFailure(res.status, data, url)) {
                    error.authRequired = true;
                    if (typeof showAuthBanner === 'function') showAuthBanner(error.message);
                }
                throw error;
            }
            return data;
        }

        const reader = res.body.getReader();
        const decoder = new TextDecoder('utf-8');
        let buffer = '';
        let finalResult = null;
        let streamErr = null;

        const dispatchBlock = block => {
            if (!block.trim()) return;
            let eventName = 'message';
            const dataLines = [];
            for (const rawLine of block.split(/\r?\n/)) {
                if (rawLine.startsWith('event:')) {
                    eventName = rawLine.slice(6).trim();
                } else if (rawLine.startsWith('data:')) {
                    dataLines.push(rawLine.slice(5).trimStart());
                }
            }
            if (!dataLines.length) return;
            let payload;
            try {
                payload = JSON.parse(dataLines.join('\n'));
            } catch (e) {
                return;
            }
            if (eventName === 'stage') {
                callbacks.onStage?.(payload.stage || '', payload);
            } else if (eventName === 'delta') {
                callbacks.onDelta?.(payload.chunk || '', Boolean(payload.reset));
            } else if (eventName === 'result') {
                finalResult = payload;
            } else if (eventName === 'error') {
                const err = new Error(payload.error || '编译流失败');
                err.status = payload.validation?.status === 'failed' ? 422 : 502;
                err.validation = payload.validation;
                const failedCompiled = payload.compiled ?? payload.candidate;
                if (failedCompiled) {
                    err.data = {
                        compiled: failedCompiled,
                        dialect: payload.dialect,
                        cache_hit: payload.cache_hit,
                        strategy: payload.strategy,
                        elapsed_ms: payload.elapsed_ms,
                        stats: payload.stats,
                        validation: payload.validation
                    };
                }
                streamErr = err;
            }
        };

        while (true) {
            const { value, done } = await reader.read();
            if (value) {
                buffer += decoder.decode(value, { stream: !done });
                const parts = buffer.split(/\r?\n\r?\n/);
                buffer = parts.pop() || '';
                for (const part of parts) {
                    dispatchBlock(part);
                }
            }
            if (done) break;
        }
        buffer += decoder.decode();
        if (buffer.trim()) {
            for (const part of buffer.split(/\r?\n\r?\n/)) {
                dispatchBlock(part);
            }
        }
        if (streamErr) throw streamErr;
        if (!finalResult) throw new Error('编译流意外中断，未收到完整结果。');
        return finalResult;
    }

    async function runCompile(noCache = false) {
        const text = document.getElementById('rawInput').value;
        if (!text.trim()) return;
        const requestSequence = ++compileRequestSequence;
        if (activeCompileAbort) {
            try { activeCompileAbort.abort(); } catch (e) {}
        }
        const controller = typeof AbortController === 'function' ? new AbortController() : null;
        activeCompileAbort = controller;
        stopCompileTimer();
        compileStartedAt = Date.now();
        compileCurrentStage = '编译中';

        const btn = document.getElementById('runBtn');
        const forceBtn = document.getElementById('forceBtn');
        const stopBtn = document.getElementById('stopBtn');
        const progressBar = document.getElementById('compileProgressBar');
        const output = document.getElementById('dslOutput');
        resetCompileResult();
        btn.textContent = '编译中...';
        btn.disabled = true;
        forceBtn.disabled = true;
        if (stopBtn) {
            stopBtn.textContent = '停止 (0.0s)';
            stopBtn.classList.remove('hidden');
        }
        if (progressBar) progressBar.classList.remove('hidden');
        updateCompileProgressDisplay();
        if (typeof setInterval === 'function') {
            compileTimerHandle = setInterval(() => {
                if (requestSequence !== compileRequestSequence) {
                    stopCompileTimer();
                    return;
                }
                updateCompileProgressDisplay();
            }, 100);
        }

        const strictGate = document.getElementById('verifyCheck').checked;
        const profile = selectedCompileProfileName();
        const options = selectedCompileOptions();
        const requestContext = currentCompileContext();
        lastCompileContext = requestContext;

        try {
            const data = await fetchCompileStream('/api/compile/stream', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                ...(controller ? { signal: controller.signal } : {}),
                body: JSON.stringify({
                    text,
                    ...(profile ? { profile } : {}),
                    domains: [...selectedDomains],
                    strategy: options.strategy,
                    parallel_chunks: options.strategy !== 'local',
                    token_encoding: options.token_encoding,
                    validation_mode: options.validation_mode,
                    ...(options.reader_profile !== undefined ? { reader_profile: options.reader_profile } : {}),
                    verify: strictGate,
                    strict_gate: strictGate,
                    no_cache: noCache
                })
            }, {
                onStage: (stage, meta = {}) => {
                    if (!compileRequestIsCurrent(text, requestContext, requestSequence)) return;
                    if (stage === 'generating') {
                        if (Number.isFinite(meta.chunk_total) && meta.chunk_total > 1) {
                            const done = Number.isFinite(meta.chunk_done) ? meta.chunk_done : 0;
                            compileCurrentStage = `并行编译中 (${done}/${meta.chunk_total} 块)`;
                            btn.textContent = `并行 ${done}/${meta.chunk_total}...`;
                        } else {
                            compileCurrentStage = '生成巴别语中';
                            btn.textContent = '生成中...';
                        }
                    } else if (stage === 'rewriting') {
                        compileCurrentStage = '结构修正中';
                        btn.textContent = '修正中...';
                    } else if (stage === 'validating') {
                        compileCurrentStage = '语义校验中';
                        btn.textContent = '校验中...';
                    }
                    updateCompileProgressDisplay();
                },
                onDelta: (chunk, reset) => {
                    if (!compileRequestIsCurrent(text, requestContext, requestSequence)) return;
                    if (reset) output.value = '';
                    if (chunk) output.value += chunk;
                }
            });

            if (!compileRequestIsCurrent(text, requestContext, requestSequence)) return;
            if (typeof data?.compiled !== 'string' || !data.compiled.trim()) {
                throw new Error('后端未返回有效的编译文本。');
            }
            const validation = normalizeValidation(data.validation);
            const expectedMethod = options.validation_mode === 'blind' ? 'blind_read' : 'llm_compare';
            const isFastShortCircuit = (options.strategy === 'auto' || options.strategy === 'local') &&
                (data.strategy === 'local_fast' || data.strategy === 'passthrough') &&
                validation.status === 'passed' && validation.method === 'local_fast';
            if (strictGate && !isFastShortCircuit && (validation.status !== 'passed' || validation.method !== expectedMethod)) {
                const error = new Error(`所选 ${options.validation_mode} 严格校验未通过验收，候选仅供检查。`);
                error.validation = validation;
                error.data = data;
                throw error;
            }
            const displayedValidation = !strictGate && !isFastShortCircuit && !['failed', 'error'].includes(validation.status) ? {
                status: 'not_run', method: 'none', policy_version: 'semantic-gate-v2',
                issues: ['本次未开启严格校验，未执行模型验收。']
            } : validation;
            renderCompileCandidate(data, displayedValidation);
            renderValidation(displayedValidation, data.reason || '');
            const forceDeepBtn = document.getElementById('forceDeepBtn');
            if (forceDeepBtn) {
                const canForceDeep = options.strategy === 'auto' &&
                    (data.strategy === 'passthrough' || data.strategy === 'local_fast');
                forceDeepBtn.classList.toggle('hidden', !canForceDeep);
            }
            if (!['failed', 'error'].includes(displayedValidation.status)) {
                const now = new Date();
                const ts = `${String(now.getHours()).padStart(2, '0')}:${String(now.getMinutes()).padStart(2, '0')}`;
                saveCompileHistory({
                    ts,
                    strategy: data.strategy || options.strategy,
                    text,
                    compiled: data.compiled,
                    origTok: data.stats?.original_tokens,
                    compTok: data.stats?.compiled_tokens,
                    elapsedMs: Number.isFinite(data.elapsed_ms) ? data.elapsed_ms : Math.max(0, Date.now() - compileStartedAt),
                    validationStatus: displayedValidation.status
                });
            }

        } catch (err) {
            if (err && err.name === 'AbortError') return;
            if (!compileRequestIsCurrent(text, requestContext, requestSequence)) return;
            resetCompileResult();
            const reported = normalizeValidation(err.validation);
            const validation = ['failed', 'error'].includes(reported.status) ? reported : {
                status: err.status === 422 ? 'failed' : 'error',
                method: 'none', policy_version: 'semantic-gate-v2', issues: reported.issues || []
            };
            renderCompileCandidate(err.data, validation);
            renderValidation(validation, err.message || '编译请求失败，请重试。');
            if (!document.getElementById('dslOutput').value && err.status === 400 &&
                /^当前配置方案 \[[^\r\n]*\] 未设置 API Key$/.test(err.message || '')) {
                toggleConfigModal(true);
            }
        } finally {
            if (requestSequence === compileRequestSequence) {
                activeCompileAbort = null;
                stopCompileTimer();
                btn.textContent = '编译';
                btn.disabled = false;
                forceBtn.disabled = false;
                if (stopBtn) {
                    stopBtn.textContent = '停止';
                    stopBtn.classList.add('hidden');
                }
                if (progressBar) progressBar.classList.add('hidden');
            }
        }
    }

    async function copyResult() {
        const out = document.getElementById('dslOutput');
        const btn = document.getElementById('copyBtn');
        if (!out.value || btn.disabled) return;
        const sequence = ++copyResultSequence;
        btn.disabled = true;
        btn.textContent = '复制中...';
        try {
            if (!navigator.clipboard?.writeText) throw new Error('Clipboard unavailable');
            await navigator.clipboard.writeText(out.value);
            if (sequence !== copyResultSequence) return;
            btn.textContent = ['failed', 'error', 'not_run'].includes(out.dataset.candidateStatus) ? '已复制候选' : '已复制';
            setTimeout(() => {
                if (sequence === copyResultSequence) btn.textContent = copyResultLabel();
            }, 1500);
        } catch (err) {
            if (sequence !== copyResultSequence) return;
            btn.textContent = '复制失败，请手动复制';
            out.focus();
            out.select();
        } finally {
            if (sequence === copyResultSequence) btn.disabled = !out.value;
        }
    }

