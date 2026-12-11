// ==================== 2. 安全 JSON 请求包装器 ====================
    async function fetchJSON(url, options = {}) {
        const reqOptions = { ...options };
        if (typeof withBabelAuthHeaders === 'function') {
            const headers = withBabelAuthHeaders(reqOptions.headers);
            if (headers !== undefined) reqOptions.headers = headers;
        }
        const res = await fetch(url, reqOptions);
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

    // ==================== 3. 算子快捷插入 ====================
    function insertOperator(sym) {
        const el = document.getElementById('rawInput');
        const start = el.selectionStart || 0;
        const end = el.selectionEnd || 0;
        const val = el.value;
        el.value = val.slice(0, start) + sym + val.slice(end);
        el.focus();
        el.selectionStart = el.selectionEnd = start + sym.length;
        updateInputCount();
    }

    // ==================== 4. 用户领域表达库 ====================
    let domainPacks = [];
    let publicSymbols = [];
    let selectedDomains = new Set();
    let domainDraft = null;
    let domainEntryIndex = 0;
    let domainEditingName = '';
    let domainLibraryDirty = false;
    let domainSavePending = false;
    let domainDraftIsCopy = false;
    const domainEntryFields = {
        id: 'deId', canonical: 'deCanonical', aliases: 'deAliases', triggers: 'deTriggers',
        use_when: 'deUseWhen', preserve: 'dePreserve', do_not_merge_with: 'deDoNotMerge'
    };

    function showDomainMessage(message, kind = '') {
        const box = document.getElementById('domainStatus');
        box.textContent = message;
        box.className = `audit-bar domain-status${kind ? ` is-${kind}` : ''}${message ? '' : ' hidden'}`;
    }

    function isBuiltinDomainExample(pack) {
        return pack.source === 'builtin' && pack.name !== 'common';
    }

    function updateDomainSelectionHint() {
        const hint = document.getElementById('domainSelectionHint');
        if (!hint) return;
        const unavailable = [...selectedDomains].filter(name => !domainPacks.some(pack => pack.name === name));
        if (unavailable.length) {
            hint.textContent = `所选领域当前不可用：${unavailable.join('、')}。请恢复领域文件或取消对应选择；编译不会静默忽略它们。`;
            return;
        }
        hint.textContent = '固定编译为高密度巴别语：关系·条件·约束；公共表达始终参与，专业词条按原文选取。';
    }

    function renderDomainChoices() {
        const box = document.getElementById('domainChoices');
        box.replaceChildren();
        const unavailable = [...selectedDomains].filter(name => !domainPacks.some(pack => pack.name === name))
            .map(name => ({ name, label: `${name}（不可用）` }));
        const packs = [{ name: 'common', label: '公共逻辑（始终启用）' }, ...domainPacks.filter(p => p.name !== 'common'), ...unavailable];
        for (const pack of packs) {
            const label = document.createElement('label');
            label.className = 'checkbox-label';
            const input = document.createElement('input');
            input.type = 'checkbox';
            input.value = pack.name;
            input.checked = pack.name === 'common' || selectedDomains.has(pack.name);
            input.disabled = pack.name === 'common';
            input.onchange = () => {
                input.checked ? selectedDomains.add(pack.name) : selectedDomains.delete(pack.name);
                updateDomainSelectionHint();
                invalidateCompileContext();
            };
            label.appendChild(input);
            const text = document.createElement('span');
            text.textContent = pack.label + (isBuiltinDomainExample(pack) ? '（示例）' : '');
            label.appendChild(text);
            box.appendChild(label);
        }
        updateDomainSelectionHint();
    }

    async function loadDomainPacks(reload = false) {
        if (reload) {
            await fetchJSON('/api/domains', {
                method: 'POST', headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ action: 'reload' })
            });
            invalidateCompileContext(true);
        }
        try {
            const data = await fetchJSON('/api/domains');
            if (!Array.isArray(data.domains) || data.domains.some(pack =>
                typeof pack.name !== 'string' || typeof pack.label !== 'string' || !Array.isArray(pack.entries))) {
                throw new Error('领域库响应格式无效。');
            }
            domainPacks = data.domains;
            publicSymbols = Array.isArray(data.public_symbols) ? data.public_symbols.filter(item =>
                typeof item.symbol === 'string' && typeof item.meaning === 'string') : [];
            const warning = document.getElementById('domainWarning');
            warning.textContent = Array.isArray(data.warning) ? data.warning.join('\n') : data.warning || '';
            warning.classList.toggle('hidden', !warning.textContent);
            renderDomainChoices();
            renderDomainSidebar();
            invalidateCompileContext();
            return data;
        } catch (error) {
            if (reload) error.domainReloaded = true;
            throw error;
        }
    }

    function renderDomainSidebar() {
        const box = document.getElementById('domainPackList');
        box.replaceChildren();
        for (const pack of domainPacks) {
            const button = document.createElement('button');
            button.type = 'button';
            button.className = 'domain-item' + (domainEditingName === pack.name ? ' active' : '');
            button.onclick = () => selectDomainPackForEdit(pack.name);
            const label = document.createElement('span');
            label.style.color = 'var(--cyan-light)';
            label.textContent = pack.label;
            const info = document.createElement('span');
            info.className = 'domain-note';
            const source = isBuiltinDomainExample(pack) ? '内置示例' :
                { builtin: '内置', global: '全局覆盖', workspace: '工作区覆盖' }[pack.source] || '来源未知';
            info.textContent = `${pack.name} · v${pack.version} · ${source} · ${pack.entries.length} 词条`;
            button.appendChild(label);
            button.appendChild(info);
            box.appendChild(button);
        }
    }

    function mayDiscardDomainDraft() {
        return !domainSavePending && (!domainLibraryDirty || confirm('领域库有未保存的修改。放弃这些修改并继续？'));
    }

    function setDomainDraft(pack, editingName) {
        domainDraft = JSON.parse(JSON.stringify(pack));
        domainEditingName = editingName;
        domainEntryIndex = 0;
        domainLibraryDirty = false;
        domainDraftIsCopy = false;
        document.getElementById('dmName').value = pack.name || '';
        document.getElementById('dmLabel').value = pack.label || '';
        document.getElementById('dmVersion').value = pack.version || 1;
        document.getElementById('dmScope').value = pack.source === 'workspace' ? 'workspace' : 'global';
        const source = isBuiltinDomainExample(pack) ? '内置示例；保存后建立同名覆盖' :
            { builtin: '内置；保存后建立同名覆盖', global: '全局覆盖', workspace: '工作区覆盖' }[pack.source] || '新领域，尚未保存';
        document.getElementById('domainSourceInfo').textContent = `当前来源：${source}。修改后需保存；编译只读取已保存的版本。`;
        showDomainMessage('');
        renderDomainSidebar();
        renderDomainEntryList();
        renderDomainEntryEditor();
        updateDomainDeleteButton();
        refreshDomainJSON();
    }

    function selectDomainPackForEdit(name, discard = false) {
        const pack = domainPacks.find(item => item.name === name);
        if (!pack || (!discard && !mayDiscardDomainDraft())) return;
        setDomainDraft(pack, name);
    }

    function newDomainEntry(id = 'new-entry') {
        return { id, canonical: '', aliases: [], triggers: [], use_when: [], preserve: [], do_not_merge_with: [], symbols: [], examples: [] };
    }

    function prepareNewDomain() {
        if (!mayDiscardDomainDraft()) return;
        setDomainDraft({ schema_version: 1, name: '', label: '', version: 1, entries: [newDomainEntry()] }, '');
        markDomainDirty();
        document.getElementById('dmName').focus();
    }

    function copyDomainPack() {
        if (!domainDraft || domainSavePending) return;
        // Collect the current form, including unsaved edits, without storage metadata.
        const pack = collectDomainPack();
        const origin = pack.name || pack.label || '当前词典';
        const scope = document.getElementById('dmScope').value;
        const base = /^[a-z][a-z0-9_-]*$/.test(pack.name) ? pack.name : 'custom-domain';
        for (let number = 1; ; number++) {
            const suffix = number === 1 ? '-copy' : `-copy-${number}`;
            const name = base.slice(0, 64 - suffix.length) + suffix;
            if (!domainPacks.some(item => item.name === name) && !selectedDomains.has(name)) {
                pack.name = name;
                break;
            }
        }
        pack.label = Array.from(pack.label || origin).slice(0, 116).join('') + '（副本）';
        pack.version = 1;
        setDomainDraft(pack, '');
        domainDraftIsCopy = true;
        document.getElementById('dmScope').value = scope;
        document.getElementById('domainSourceInfo').textContent = `复制来源：${origin}。这是未保存的新词典，保存后可勾选用于编译。`;
        markDomainDirty();
        showDomainMessage('已复制当前编辑内容为新草稿。请确认新词典标识与保存位置，再保存。');
        document.getElementById('dmName').focus();
    }

    function currentDomainEntry() { return domainDraft?.entries[domainEntryIndex]; }

    function markDomainDirty() {
        if (domainSavePending || !domainDraft) return;
        domainLibraryDirty = true;
        showDomainMessage('未保存：编译仍使用已保存的版本。');
        updateDomainDeleteButton();
        refreshDomainJSON();
    }

    function updateDomainEntryField(field, value) {
        const entry = currentDomainEntry();
        if (!entry || domainSavePending || !Object.hasOwn(domainEntryFields, field)) return;
        entry[field] = ['id', 'canonical'].includes(field) ? value : value.split(/\r?\n/).map(line => line.trim()).filter(Boolean);
        if (field === 'id' || field === 'canonical') renderDomainEntryList();
        markDomainDirty();
    }

    function renderDomainEntryList() {
        const box = document.getElementById('domainEntryList');
        box.replaceChildren();
        (domainDraft?.entries || []).forEach((entry, index) => {
            const button = document.createElement('button');
            button.type = 'button';
            button.className = 'btn' + (index === domainEntryIndex ? ' active' : '');
            button.textContent = entry.canonical || entry.id || `词条 ${index + 1}`;
            button.onclick = () => {
                if (domainSavePending) return;
                domainEntryIndex = index;
                renderDomainEntryList();
                renderDomainEntryEditor();
            };
            box.appendChild(button);
        });
    }

    function renderDomainEntryEditor() {
        const entry = currentDomainEntry();
        document.getElementById('domainEntryEditor').classList.toggle('hidden', !entry);
        if (!entry) return;
        for (const [field, id] of Object.entries(domainEntryFields)) {
            document.getElementById(id).value = Array.isArray(entry[field]) ? entry[field].join('\n') : entry[field] || '';
        }
        document.getElementById('deleteDomainEntryBtn').disabled = domainDraft.entries.length <= 1;
        renderDomainSymbolRows();
        renderDomainExampleRows();
    }

    function addDomainEntry() {
        if (!domainDraft || domainSavePending) return;
        if (domainDraft.entries.length >= 128) return showDomainMessage('每个领域最多 128 个词条。', 'error');
        let index = domainDraft.entries.length + 1;
        while (domainDraft.entries.some(entry => entry.id === `entry-${index}`)) index++;
        domainDraft.entries.push(newDomainEntry(`entry-${index}`));
        domainEntryIndex = domainDraft.entries.length - 1;
        renderDomainEntryList();
        renderDomainEntryEditor();
        markDomainDirty();
        document.getElementById('deCanonical').focus();
    }

    function removeDomainEntry() {
        if (!domainDraft || domainSavePending || domainDraft.entries.length <= 1) return;
        domainDraft.entries.splice(domainEntryIndex, 1);
        domainEntryIndex = Math.min(domainEntryIndex, domainDraft.entries.length - 1);
        renderDomainEntryList();
        renderDomainEntryEditor();
        markDomainDirty();
    }

    function renderDomainSymbolRows() {
        const box = document.getElementById('domainSymbolRows');
        box.replaceChildren();
        const entry = currentDomainEntry();
        if (!entry) return;
        (entry.symbols || []).forEach((symbol, index) => {
            const row = document.createElement('div');
            row.className = 'domain-row';
            const select = document.createElement('select');
            select.className = 'form-input';
            select.setAttribute('aria-label', `符号 ${index + 1}：公共符号`);
            const empty = document.createElement('option');
            empty.value = '';
            empty.textContent = '请选择';
            select.appendChild(empty);
            for (const item of publicSymbols) {
                const option = document.createElement('option');
                option.value = item.symbol;
                option.textContent = item.symbol;
                select.appendChild(option);
            }
            const known = publicSymbols.find(item => item.symbol === symbol.symbol);
            if (symbol.symbol && !known) {
                const unsupported = document.createElement('option');
                unsupported.value = symbol.symbol;
                unsupported.textContent = `${symbol.symbol}（不受支持）`;
                select.appendChild(unsupported);
            }
            select.value = symbol.symbol || '';
            const meaning = document.createElement('input');
            meaning.className = 'form-input';
            meaning.readOnly = true;
            meaning.value = symbol.meaning || '';
            meaning.placeholder = '选用后显示标准含义';
            meaning.setAttribute('aria-label', `符号 ${index + 1}：标准含义（只读）`);
            select.onchange = () => {
                const selected = publicSymbols.find(item => item.symbol === select.value);
                symbol.symbol = selected?.symbol || '';
                symbol.meaning = selected?.meaning || '';
                renderDomainSymbolRows();
                markDomainDirty();
            };
            row.appendChild(select);
            row.appendChild(meaning);
            const remove = document.createElement('button');
            remove.type = 'button';
            remove.className = 'btn btn-danger';
            remove.textContent = '移除';
            remove.setAttribute('aria-label', `移除符号 ${index + 1}`);
            remove.onclick = () => { entry.symbols.splice(index, 1); renderDomainSymbolRows(); markDomainDirty(); };
            row.appendChild(remove);
            box.appendChild(row);
            if (symbol.symbol && (!known || known.meaning !== symbol.meaning)) {
                const warning = document.createElement('div');
                warning.className = 'domain-note';
                warning.style.color = 'var(--danger)';
                warning.textContent = `符号 ${index + 1} 不在目录中或含义与标准不一致，请重新从目录选用后再保存。`;
                box.appendChild(warning);
            }
        });
        if (!entry.symbols?.length) box.textContent = '此词条暂未指定公共符号，可直接使用领域术语。';
    }

    function addDomainSymbol() {
        const entry = currentDomainEntry();
        if (!entry || domainSavePending) return;
        entry.symbols ||= [];
        if (entry.symbols.length >= 16) return showDomainMessage('每个词条最多 16 个公共符号。', 'error');
        entry.symbols.push({ symbol: '', meaning: '' });
        renderDomainSymbolRows();
        markDomainDirty();
    }

    function renderDomainExampleRows() {
        const box = document.getElementById('domainExampleRows');
        box.replaceChildren();
        const entry = currentDomainEntry();
        if (!entry) return;
        (entry.examples || []).forEach((example, index) => {
            const row = document.createElement('div');
            row.className = 'domain-example';
            for (const [field, label] of [['input', '输入原文'], ['output', '等义候选']]) {
                const title = document.createElement('label');
                title.className = 'form-group';
                const caption = document.createElement('span');
                caption.className = 'form-label';
                caption.textContent = `示例 ${index + 1} · ${label}`;
                const input = document.createElement('textarea');
                input.className = 'form-input';
                input.rows = 2;
                input.value = example[field] || '';
                input.setAttribute('aria-label', `示例 ${index + 1}：${label}`);
                input.oninput = () => { example[field] = input.value; markDomainDirty(); };
                title.appendChild(caption);
                title.appendChild(input);
                row.appendChild(title);
            }
            const remove = document.createElement('button');
            remove.type = 'button';
            remove.className = 'btn btn-danger';
            remove.textContent = `移除示例 ${index + 1}`;
            remove.onclick = () => { entry.examples.splice(index, 1); renderDomainExampleRows(); markDomainDirty(); };
            row.appendChild(remove);
            box.appendChild(row);
        });
        if (!entry.examples?.length) box.textContent = '尚无示例。示例应保留原文已有信息，不补写业务要求。';
    }

    function addDomainExample() {
        const entry = currentDomainEntry();
        if (!entry || domainSavePending) return;
        entry.examples ||= [];
        if (entry.examples.length >= 4) return showDomainMessage('每个词条最多 4 组示例。', 'error');
        entry.examples.push({ input: '', output: '' });
        renderDomainExampleRows();
        markDomainDirty();
    }

    function collectDomainPack() {
        return {
            schema_version: 1,
            name: document.getElementById('dmName').value.trim(),
            label: document.getElementById('dmLabel').value.trim(),
            version: Number(document.getElementById('dmVersion').value),
            entries: JSON.parse(JSON.stringify(domainDraft?.entries || []))
        };
    }

    function refreshDomainJSON() {
        document.getElementById('domainJSON').value = domainDraft ? JSON.stringify(collectDomainPack(), null, 2) : '';
    }

    function validateDomainEditor(pack) {
        if (!/^[a-z][a-z0-9_-]{0,63}$/.test(pack.name)) throw new Error('领域标识须以小写字母开头，只含小写字母、数字、下划线或连字符。');
        if (!pack.label) throw new Error('请填写领域显示名称。');
        if (!Number.isSafeInteger(pack.version) || pack.version < 1) throw new Error('词典版本必须为正整数。');
        if (!pack.entries.length) throw new Error('领域至少需要一个词条。');
        const ids = new Set();
        for (const entry of pack.entries) {
            if (!entry.id?.trim() || ids.has(entry.id)) throw new Error('词条标识不能为空或重复。');
            ids.add(entry.id);
            if (!entry.canonical?.trim()) throw new Error(`词条 ${entry.id} 缺少公开术语或关系名称。`);
            if (!entry.use_when?.length) throw new Error(`词条 ${entry.id} 至少需要一条适用条件。`);
            if ((entry.symbols || []).some(item => !item.symbol.trim() || !item.meaning.trim())) throw new Error(`词条 ${entry.id} 的符号和公开含义都必须填写。`);
            if ((entry.symbols || []).some(item => !publicSymbols.some(known => known.symbol === item.symbol && known.meaning === item.meaning))) {
                throw new Error(`词条 ${entry.id} 含有未支持的符号或自定义含义，请从公共符号目录重新选择。`);
            }
            if ((entry.examples || []).some(item => !item.input.trim() || !item.output.trim())) throw new Error(`词条 ${entry.id} 的示例输入和输出都必须填写。`);
        }
    }

    function updateDomainDeleteButton() {
        document.getElementById('copyDomainBtn').disabled = domainSavePending || !domainDraft;
        const button = document.getElementById('deleteDomainBtn');
        const scope = document.getElementById('dmScope').value;
        const pack = domainPacks.find(item => item.name === domainEditingName);
        const sameName = document.getElementById('dmName').value.trim() === domainEditingName;
        const canDelete = pack && pack.source === scope && sameName;
        button.disabled = domainSavePending || !canDelete;
        button.textContent = canDelete ? `删除${scope === 'workspace' ? '工作区' : '全局'}覆盖` :
            pack?.source === 'builtin' ? '内置领域不可删除' : '此位置无当前覆盖';
    }

    function setDomainBusy(busy) {
        domainSavePending = busy;
        document.getElementById('domainModal').querySelectorAll('input, textarea, select, button').forEach(el => el.disabled = busy);
        if (!busy) {
            updateDomainDeleteButton();
            document.getElementById('deleteDomainEntryBtn').disabled = (domainDraft?.entries.length || 0) <= 1;
        }
    }

    async function saveDomainPack() {
        if (!domainDraft || domainSavePending) return;
        let saved = false;
        try {
            const pack = collectDomainPack();
            validateDomainEditor(pack);
            if (domainDraftIsCopy && domainPacks.some(item => item.name === pack.name)) {
                throw new Error('复制的新词典须使用未占用的领域标识，请修改后保存。');
            }
            const scope = document.getElementById('dmScope').value;
            setDomainBusy(true);
            showDomainMessage('正在保存领域…');
            await fetchJSON('/api/domains', { method: 'POST', headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ action: 'save', scope, domain: pack }) });
            saved = true;
            if (pack.name === 'common' || selectedDomains.has(pack.name)) invalidateCompileContext(true);
            await loadDomainPacks();
            const effective = domainPacks.find(item => item.name === pack.name);
            if (!effective) throw new Error('刷新后未找到该领域，请检查加载警告。');
            selectDomainPackForEdit(pack.name, true);
            showDomainMessage(effective?.source !== scope ?
                '保存成功；当前生效的是更高优先级的覆盖。请检查当前来源。' :
                '领域已保存并加载。勾选该领域后用于编译；示例与词条尚不代表跨模型验证结果。', 'passed');
        } catch (error) {
            showDomainMessage(saved ? `领域已保存，但刷新未完成：${error.message} 当前草稿已保留，请重载确认。` :
                `保存失败：${error.message}`, 'error');
        } finally {
            setDomainBusy(false);
        }
    }

    async function deleteDomainPack() {
        if (domainSavePending || document.getElementById('deleteDomainBtn').disabled) return;
        const name = domainEditingName;
        const scope = document.getElementById('dmScope').value;
        if (!confirm(`删除 ${name} 的${scope === 'workspace' ? '工作区' : '全局'}覆盖？下一层同名领域会重新生效；未保存修改会丢弃。`)) return;
        let deleted = false;
        try {
            setDomainBusy(true);
            await fetchJSON('/api/domains', { method: 'POST', headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ action: 'delete', scope, name }) });
            deleted = true;
            if (name === 'common' || selectedDomains.has(name)) invalidateCompileContext(true);
            await loadDomainPacks();
            if (!domainPacks.some(pack => pack.name === name)) {
                selectedDomains.delete(name);
                renderDomainChoices();
            }
            const next = domainPacks.find(pack => pack.name === name) || domainPacks[0];
            if (next) selectDomainPackForEdit(next.name, true);
            showDomainMessage('覆盖已删除；当前显示重新加载后的生效版本。', 'passed');
        } catch (error) {
            showDomainMessage(deleted ? `覆盖已删除，但刷新未完成：${error.message} 当前显示尚未同步，请重载确认。` :
                `删除失败：${error.message}`, 'error');
        } finally {
            setDomainBusy(false);
        }
    }

    async function reloadDomainLibrary() {
        if (!mayDiscardDomainDraft()) return;
        try {
            setDomainBusy(true);
            showDomainMessage('正在从磁盘重载领域库…');
            const name = domainEditingName;
            await loadDomainPacks(true);
            const next = domainPacks.find(pack => pack.name === name) || domainPacks[0];
            if (next) selectDomainPackForEdit(next.name, true);
            showDomainMessage('领域库已从磁盘重载。');
        } catch (error) {
            showDomainMessage(error.domainReloaded ?
                `词典已重载，但列表刷新未完成：${error.message} 当前草稿已保留。` :
                `重载失败：${error.message}`, 'error');
        } finally {
            setDomainBusy(false);
        }
    }

    async function toggleDomainModal(show) {
        if (domainSavePending) return;
        switchTab(show ? 'domains' : lastWorkTab);
        if (!show) return;
        try {
            await loadDomainPacks();
            if (!domainLibraryDirty && domainPacks.length) {
                const current = domainPacks.find(pack => pack.name === domainEditingName) || domainPacks[0];
                selectDomainPackForEdit(current.name, true);
            }
        } catch (error) {
            showDomainMessage(`加载领域失败：${error.message}`, 'error');
        }
    }

    