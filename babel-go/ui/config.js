// ==================== 5. 配置持久化与多方案管理 ====================
    let serverConfig = { active_profile: 'default', profiles: {} };
    const LOCAL_BACKUP_KEY = 'babel_dsl_backup_v2';

    document.getElementById('proxyEndpointOpenAI').textContent = `${window.location.origin}/v1`;
    document.getElementById('proxyEndpointAnthropic').textContent = `${window.location.origin}`;
    const geminiEndpointInitEl = document.getElementById('proxyEndpointGemini');
    if (geminiEndpointInitEl) geminiEndpointInitEl.textContent = `${window.location.origin}`;

    async function loadInitConfig() {
        // Credentials live in the server-side profile, never browser backups.
        // Remove the older plaintext copy without using it to restore settings.
        try {
            const backup = JSON.parse(localStorage.getItem(LOCAL_BACKUP_KEY) || 'null');
            if (backup && typeof backup === 'object') {
                let mutated = false;
                for (const sensitiveKey of ['api_key', 'base_url', 'upstream_url', 'upstream_openai', 'upstream_anthropic', 'upstream_gemini']) {
                    if (Object.prototype.hasOwnProperty.call(backup, sensitiveKey)) {
                        delete backup[sensitiveKey];
                        mutated = true;
                    }
                }
                if (mutated) {
                    localStorage.setItem(LOCAL_BACKUP_KEY, JSON.stringify(backup));
                }
            }
        } catch (e) {}
        try {
            serverConfig = await fetchJSON('/api/config');
            renderProfileSelectors();
        } catch (e) {
            console.error('加载配置失败:', e);
        }
    }

    function renderProfileSelectors() {
        const headerSel = document.getElementById('headerProfileSelect');
        const modalSel = document.getElementById('modalProfileSelect');
        headerSel.innerHTML = '';
        modalSel.innerHTML = '';

        Object.keys(serverConfig.profiles || {}).forEach(name => {
            headerSel.add(new Option(name, name, false, name === serverConfig.active_profile));
            modalSel.add(new Option(name, name, false, name === serverConfig.active_profile));
        });
        headerSel.value = serverConfig.active_profile;
        modalSel.value = serverConfig.active_profile;

        const active = serverConfig.profiles[serverConfig.active_profile];
        if (active) {
            const modelBadge = document.getElementById('headerModelBadge');
            modelBadge.textContent = `${active.model || '未设模型'}${active.has_api_key ? '' : ' · 缺Key'}`;
            modelBadge.classList.toggle('is-warn', !active.has_api_key);
            fillFormFromProfile(serverConfig.active_profile);
        }
        populateReaderProfiles('readerProfileSelect', document.getElementById('readerProfileSelect').value, true);
        renderCacheSummary();
        updateCompileOptionsHint();
    }

    function setSelectValue(id, value) {
        const select = document.getElementById(id);
        if (![...select.options].some(option => option.value === value)) {
            const option = document.createElement('option');
            option.value = value;
            option.textContent = `${value}（当前不可用）`;
            select.appendChild(option);
        }
        select.value = value;
    }

    function populateReaderProfiles(id, selected = '', allowInherit = false) {
        const select = document.getElementById(id);
        select.replaceChildren();
        function add(value, label) {
            const option = document.createElement('option');
            option.value = value;
            option.textContent = label;
            select.appendChild(option);
        }
        if (allowInherit) add('', '继承方案');
        add(allowInherit ? 'same' : '', '与编译方案相同');
        Object.entries(serverConfig.profiles || {}).forEach(([name, profile]) => {
            add(allowInherit ? `profile:${name}` : name, `${name} · ${profile.model || '未设模型'}`);
        });
        setSelectValue(id, selected || '');
    }

    function selectedCompileProfileName() {
        return document.getElementById('headerProfileSelect').value ||
            (serverConfig.profiles[serverConfig.active_profile] ? serverConfig.active_profile : '');
    }

    function selectedCompileOptions() {
        const active = serverConfig.profiles[selectedCompileProfileName()] || {};
        const reader = document.getElementById('readerProfileSelect').value;
        const options = {
            strategy: document.getElementById('compileStrategy')?.value || 'auto',
            token_encoding: document.getElementById('tokenEncodingSelect').value || active.token_encoding || 'estimate',
            validation_mode: document.getElementById('validationModeSelect').value || active.validation_mode || 'compare',
            effective_reader: reader === 'same' ? '' : reader.startsWith('profile:') ? reader.slice(8) : active.reader_profile || ''
        };
        // Omitted means inherit; an explicit empty string means use the current
        // compiler profile even when the saved profile names another reader.
        if (reader === 'same') options.reader_profile = '';
        else if (reader.startsWith('profile:')) options.reader_profile = reader.slice(8);
        return options;
    }

    function updateCompileOptionsHint() {
        const options = selectedCompileOptions();
        const strict = document.getElementById('verifyCheck').checked;
        const blind = options.validation_mode === 'blind';
        document.getElementById('readerProfileSelect').disabled = !strict || !blind;
        const validation = !strict ? '严格校验未开启：本次不执行模型验收。' : blind
            ? `盲读：阅读器 ${options.effective_reader || '与编译方案相同'} 只看候选，随后对照原文；比 compare 额外调用一次阅读器。`
            : '对照：同一审计调用读取原文与候选。';
        document.getElementById('compileOptionsHint').textContent = `目标计数：${options.token_encoding}（文本本体，不含请求包装）；编码不根据编译模型推测。${validation}`;
        updateRoutePreview();
        invalidateCompileContext();
    }

    function updateConfigValidationHint() {
        const blind = document.getElementById('cfgValidationMode').value === 'blind';
        document.getElementById('cfgReaderProfile').disabled = !blind;
        document.getElementById('cfgValidationHint').textContent = blind
            ? '仅在严格校验开启时执行。阅读器只看候选；相对 compare，增加一次阅读器调用。使用同一模型方案也会单独发起阅读请求。'
            : 'compare 在同一次审计调用中对照原文和候选；阅读器选择只在 blind 模式生效。';
    }

    function fillFormFromProfile(name) {
        const p = serverConfig.profiles[name];
        if (!p) return;
        document.getElementById('cfgProfileName').value = p.name || name;
        document.getElementById('cfgBaseUrl').value = p.base_url || '';
        document.getElementById('cfgModel').value = p.model || '';
        document.getElementById('cfgUpstreamUrl').value = p.upstream_url || '';
        const upOpenAIEl = document.getElementById('cfgUpstreamOpenAI');
        if (upOpenAIEl) upOpenAIEl.value = p.upstream_openai || '';
        const upAnthEl = document.getElementById('cfgUpstreamAnthropic');
        if (upAnthEl) upAnthEl.value = p.upstream_anthropic || '';
        const upGemEl = document.getElementById('cfgUpstreamGemini');
        if (upGemEl) upGemEl.value = p.upstream_gemini || '';
        setSelectValue('cfgTokenEncoding', p.token_encoding || 'estimate');
        setSelectValue('cfgValidationMode', p.validation_mode || 'compare');
        populateReaderProfiles('cfgReaderProfile', p.reader_profile || '');
        populateReaderProfiles('cfgAuditProfile', p.audit_profile || '');
        setSelectValue('cfgReasoningEffort', p.reasoning_effort || '');
        const disableThinkingEl = document.getElementById('cfgDisableThinking');
        if (disableThinkingEl) disableThinkingEl.checked = Boolean(p.disable_thinking);
        const setNumVal = (id, val) => {
            const el = document.getElementById(id);
            if (el) el.value = (typeof val === 'number' && Number.isFinite(val) && val > 0) ? String(val) : '';
        };
        setNumVal('cfgCompilerInputPrice', p.compiler_input_usd_per_1m);
        setNumVal('cfgCompilerOutputPrice', p.compiler_output_usd_per_1m);
        setNumVal('cfgConsumerInputPrice', p.consumer_input_usd_per_1m);
        setNumVal('cfgCacheReadDiscount', p.cache_read_discount);
        updateConfigValidationHint();
        document.getElementById('cfgApiKey').value = '';
        document.getElementById('cfgApiKey').placeholder = p.has_api_key
            ? `已保存 (${p.api_key_masked})，留空则保持不变`
            : '请输入 API Key (sk-... 或 env:VAR_NAME)';
        resetConnStatus();
    }

    function applyPreset(name, baseUrl, model, disableThinking = false) {
        document.getElementById('cfgProfileName').value = name;
        document.getElementById('cfgBaseUrl').value = baseUrl;
        document.getElementById('cfgModel').value = model;
        const disableEl = document.getElementById('cfgDisableThinking');
        if (disableEl) disableEl.checked = Boolean(disableThinking);
        const effortEl = document.getElementById('cfgReasoningEffort');
        if (effortEl && disableThinking) effortEl.value = '';
        resetConnStatus();
    }

    function applyPricingPreset(compilerIn, compilerOut, consumerIn, cacheDiscount) {
        const assign = (id, val) => {
            const el = document.getElementById(id);
            if (el) el.value = val === undefined || val === null ? '' : String(val);
        };
        assign('cfgCompilerInputPrice', compilerIn);
        assign('cfgCompilerOutputPrice', compilerOut);
        assign('cfgConsumerInputPrice', consumerIn);
        assign('cfgCacheReadDiscount', cacheDiscount);
    }

    // ==================== 5.1 模型连通性测试 ====================
    const CONN_IDLE_TEXT = '按当前表单地址发送 POST，/v1 基址自动补 /chat/completions，无需先保存';

    function setConnStatus(kind, text, hints = []) {
        const box = document.getElementById('cfgTestResult');
        if (!box) return;
        box.className = 'conn-status' + (kind ? ' ' + kind : '');
        box.textContent = text;
        hints.filter(Boolean).forEach(line => {
            const span = document.createElement('span');
            span.className = 'conn-hint';
            span.textContent = line;
            box.appendChild(span);
        });
    }

    function resetConnStatus() {
        setConnStatus('', CONN_IDLE_TEXT, []);
    }

    async function testModelConnection() {
        const btn = document.getElementById('cfgTestBtn');
        const payload = {
            profile_name: document.getElementById('cfgProfileName').value.trim() || 'default',
            api_key: document.getElementById('cfgApiKey').value.trim(),
            base_url: document.getElementById('cfgBaseUrl').value.trim(),
            model: document.getElementById('cfgModel').value.trim(),
            disable_thinking: Boolean(document.getElementById('cfgDisableThinking')?.checked),
            reasoning_effort: document.getElementById('cfgReasoningEffort')?.value || ''
        };

        btn.disabled = true;
        btn.textContent = '测试中…';
        setConnStatus('pending', payload.base_url ? `正在向 ${payload.base_url} 发送 POST …` : '正在检查请求 URL …', []);

        try {
            const r = await fetchJSON('/api/config/test', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(payload)
            });
            const meta = [
                r.status_code ? `HTTP ${r.status_code}` : '',
                r.latency_ms != null ? `${r.latency_ms}ms` : '',
                r.target_url || ''
            ].filter(Boolean).join(' · ');

            if (r.ok) {
                const okHints = [meta];
                if (Number.isFinite(r.latency_ms) && r.latency_ms > 2000 && !payload.disable_thinking) {
                    okHints.push('提示: 首响超过 2000ms，如使用推理/混合思考模型（如 deepseek-flash），建议勾选「关闭思考模式」');
                }
                setConnStatus('ok', `连接正常：${r.detail}`, okHints);
            } else {
                setConnStatus('err', `连接失败：${r.detail}`, [r.hint ? `建议: ${r.hint}` : '', meta]);
            }
        } catch (e) {
            setConnStatus('err', `连接失败：${e.message}`, []);
        } finally {
            btn.disabled = false;
            btn.textContent = '测试连接';
        }
    }

    async function quickSwitchProfile(name) {
        document.getElementById('headerProfileSelect').value = name;
        updateCompileOptionsHint();
        await fetchJSON('/api/config', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ action: 'switch', profile_name: name })
        });
        await loadInitConfig();
    }

    async function saveProfileConfig() {
        const profileName = document.getElementById('cfgProfileName').value.trim() || 'default';
        const apiKey = document.getElementById('cfgApiKey').value.trim();
        const baseUrl = document.getElementById('cfgBaseUrl').value.trim();
        const model = document.getElementById('cfgModel').value.trim();
        const upstreamUrl = document.getElementById('cfgUpstreamUrl').value.trim();
        const upstreamOpenAI = document.getElementById('cfgUpstreamOpenAI')?.value.trim() || '';
        const upstreamAnthropic = document.getElementById('cfgUpstreamAnthropic')?.value.trim() || '';
        const upstreamGemini = document.getElementById('cfgUpstreamGemini')?.value.trim() || '';
        const tokenEncoding = document.getElementById('cfgTokenEncoding').value || 'estimate';
        const validationMode = document.getElementById('cfgValidationMode').value || 'compare';
        const readerProfile = document.getElementById('cfgReaderProfile').value;
        const auditProfile = document.getElementById('cfgAuditProfile').value;
        const disableThinking = Boolean(document.getElementById('cfgDisableThinking').checked);
        const reasoningEffort = document.getElementById('cfgReasoningEffort').value;
        const parsePriceVal = id => {
            const raw = document.getElementById(id)?.value?.trim() || '';
            if (!raw) return 0;
            const num = Number(raw);
            return Number.isFinite(num) && num >= 0 ? num : NaN;
        };
        const compilerInputPrice = parsePriceVal('cfgCompilerInputPrice');
        const compilerOutputPrice = parsePriceVal('cfgCompilerOutputPrice');
        const consumerInputPrice = parsePriceVal('cfgConsumerInputPrice');
        const cacheReadDiscount = parsePriceVal('cfgCacheReadDiscount');
        if ([compilerInputPrice, compilerOutputPrice, consumerInputPrice, cacheReadDiscount].some(Number.isNaN) || cacheReadDiscount > 1) {
            alert('费率需为非负数字，缓存读取折扣率需在 0 至 1 之间');
            return;
        }

        try {
            await fetchJSON('/api/config', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    action: 'save',
                    profile_name: profileName,
                    api_key: apiKey,
                    base_url: baseUrl,
                    model: model,
                    upstream_url: upstreamUrl,
                    upstream_openai: upstreamOpenAI,
                    upstream_anthropic: upstreamAnthropic,
                    upstream_gemini: upstreamGemini,
                    token_encoding: tokenEncoding,
                    validation_mode: validationMode,
                    reader_profile: readerProfile,
                    audit_profile: auditProfile,
                    disable_thinking: disableThinking,
                    reasoning_effort: reasoningEffort,
                    compiler_input_usd_per_1m: compilerInputPrice,
                    compiler_output_usd_per_1m: compilerOutputPrice,
                    consumer_input_usd_per_1m: consumerInputPrice,
                    cache_read_discount: cacheReadDiscount
                })
            });
            invalidateCompileContext(true);

            localStorage.setItem(LOCAL_BACKUP_KEY, JSON.stringify({
                profile_name: profileName,
                model: model,
                token_encoding: tokenEncoding,
                validation_mode: validationMode,
                reader_profile: readerProfile,
                audit_profile: auditProfile,
                disable_thinking: disableThinking,
                reasoning_effort: reasoningEffort,
                compiler_input_usd_per_1m: compilerInputPrice,
                compiler_output_usd_per_1m: compilerOutputPrice,
                consumer_input_usd_per_1m: consumerInputPrice,
                cache_read_discount: cacheReadDiscount
            }));

            await loadInitConfig();
            toggleConfigModal(false);
        } catch (e) {
            alert(e.message);
        }
    }

    async function deleteCurrentProfile() {
        const name = document.getElementById('modalProfileSelect').value;
        if (!confirm(`确定删除配置方案 [${name}] 吗？`)) return;
        try {
            await fetchJSON('/api/config', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ action: 'delete', profile_name: name })
            });
            await loadInitConfig();
        } catch (e) {
            alert(e.message);
        }
    }

    async function shutdownLocalService() {
        if (typeof confirm === 'function' && !confirm('确定停止当前本机 Babel 服务与透明代理？')) return;
        const btn = document.getElementById('shutdownServiceBtn');
        if (btn) btn.disabled = true;
        try {
            await fetchJSON('/api/shutdown', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: '{}'
            });
            if (btn) btn.textContent = '服务已停止';
        } catch (e) {
            if (btn) btn.disabled = false;
            if (typeof alert === 'function') alert(e.message || '停止服务失败');
        }
    }

    const modalReturnFocus = new Map();
    function setModalVisible(id, show) {
        const modal = document.getElementById(id);
        const wasOpen = !modal.classList.contains('hidden');
        if (show && !wasOpen) modalReturnFocus.set(id, document.activeElement);
        modal.classList.toggle('hidden', !show);
        if (show && !wasOpen) {
            modal.querySelectorAll('button:not(:disabled), input:not(:disabled), select:not(:disabled)')[0]?.focus();
        } else if (!show && wasOpen) {
            modalReturnFocus.get(id)?.focus();
            modalReturnFocus.delete(id);
        }
    }

    function formatCacheBytes(bytes) {
        const n = Number(bytes || 0);
        if (!Number.isFinite(n) || n <= 0) return '0 B';
        if (n < 1024) return `${n} B`;
        if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
        return `${(n / (1024 * 1024)).toFixed(2)} MB`;
    }

    function renderCacheSummary() {
        const info = document.getElementById('cfgCacheInfo');
        if (!info) return;
        const count = Number(serverConfig.cache_count || 0);
        const bytes = Number(serverConfig.cache_bytes || 0);
        info.textContent = `编译缓存：${count} 条 (${formatCacheBytes(bytes)})`;
        info.title = serverConfig.cache_path || '';
    }

    async function clearRuntimeCache() {
        if (!confirm('确定清空本地编译缓存、校验缓存与负缓存吗？不会影响已保存的模型配置与密钥。')) return;
        const btn = document.getElementById('cfgClearCacheBtn');
        const info = document.getElementById('cfgCacheInfo');
        if (btn) btn.disabled = true;
        try {
            const res = await fetchJSON('/api/config', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ action: 'clear_cache' })
            });
            serverConfig.cache_count = Number(res?.cache_count || 0);
            serverConfig.cache_bytes = Number(res?.cache_bytes || 0);
            if (info) {
                info.textContent = `已清空 ${res?.cleared_entries ?? 0} 条磁盘缓存及内存校验/负缓存（当前 0 条 · 0 B）`;
            }
        } catch (e) {
            if (info) info.textContent = `清空缓存失败：${e.message || '请求异常'}`;
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    function toggleConfigModal(show) {
        setModalVisible('configModal', show);
        if (show) {
            fillFormFromProfile(serverConfig.active_profile);
            renderCacheSummary();
        }
    }

    