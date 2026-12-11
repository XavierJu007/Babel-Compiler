    const HISTORY_DEFAULT_PAGE_SIZE = 20;
    const HISTORY_PREVIEW_CHARS = 6000;
    const HISTORY_DETAIL_CACHE_MAX = 40;
    const HISTORY_EXPORT_BATCH_SIZE = 100;
    const HISTORY_EXPORT_MAX_RECORDS = 10000;

    let latestAuditHistoryEntries = [];
    let latestAuditHistoryPagination = null;
    let latestAuditHistorySummary = null;
    let latestAuditHistoryStorage = null;
    let historySourceFilter = 'all';
    let historyPage = 1;
    let historyPageSize = HISTORY_DEFAULT_PAGE_SIZE;
    let historySearchTimer = null;
    let lastRenderedHistoryKey = '';
    let lastRenderedHistorySummaryKey = '';
    let lastRenderedHistoryPaginationKey = '';
    let loadHistoryRequestSeq = 0;
    let loadHistoryAbortController = null;
    const expandedHistoryIds = new Set();
    const expandedHistoryCols = new Set();
    const historyDetailCache = new Map();
    const historyDetailLoading = new Set();

    function historyRightHeader(item) {
        if (!item) return '记录文本（决策未提供）';
        if (item.source === 'compile') {
            if (item.decision === 'failed') return '编译输出（失败 / 未通过校验）';
            return '编译输出（脱敏快照）';
        }
        if (item.decision === 'failed') return '记录文本（编译失败）';
        return proxyLogRightHeader(item);
    }

    function cacheHistoryDetail(id, detail) {
        if (!id || !detail) return;
        if (historyDetailCache.has(id)) historyDetailCache.delete(id);
        historyDetailCache.set(id, detail);
        while (historyDetailCache.size > HISTORY_DETAIL_CACHE_MAX) {
            const oldestKey = historyDetailCache.keys().next().value;
            historyDetailCache.delete(oldestKey);
        }
    }

    async function fetchAuditHistoryDetail(id) {
        if (!id) return null;
        if (historyDetailCache.has(id)) return historyDetailCache.get(id);
        const res = await fetchJSON(`/api/history?id=${encodeURIComponent(id)}`);
        const entry = res?.entry || null;
        if (entry) cacheHistoryDetail(id, entry);
        return entry;
    }

    function resolveHistoryDetail(item) {
        if (!item) return null;
        if (!item.text_omitted) return item;
        return historyDetailCache.get(item.id) || null;
    }

    async function ensureHistoryDetailLoaded(item) {
        if (!item || !item.id || !item.text_omitted) return;
        if (historyDetailCache.has(item.id) || historyDetailLoading.has(item.id)) return;
        historyDetailLoading.add(item.id);
        lastRenderedHistoryKey = '';
        renderAuditHistoryEntries();
        try {
            const detail = await fetchAuditHistoryDetail(item.id);
            if (!detail) {
                cacheHistoryDetail(item.id, { ...item, text_omitted: false, _loadError: '该历史审计记录已过期或被淘汰' });
            }
        } catch (e) {
            cacheHistoryDetail(item.id, { ...item, text_omitted: false, _loadError: e.message || '加载失败' });
        } finally {
            historyDetailLoading.delete(item.id);
            lastRenderedHistoryKey = '';
            renderAuditHistoryEntries();
        }
    }

    function toggleHistoryEntryExpand(item) {
        if (!item || !item.id) return;
        if (expandedHistoryIds.has(item.id)) {
            expandedHistoryIds.delete(item.id);
            lastRenderedHistoryKey = '';
            renderAuditHistoryEntries();
            return;
        }
        expandedHistoryIds.add(item.id);
        lastRenderedHistoryKey = '';
        renderAuditHistoryEntries();
        if (item.text_omitted) {
            ensureHistoryDetailLoaded(item);
        }
    }

    function toggleAllVisibleHistory() {
        const visible = latestAuditHistoryEntries.slice();
        if (!visible.length) return;
        const allExpanded = visible.every(item => expandedHistoryIds.has(item.id));
        if (allExpanded) {
            for (const item of visible) expandedHistoryIds.delete(item.id);
            lastRenderedHistoryKey = '';
            renderAuditHistoryEntries();
            return;
        }
        for (const item of visible) expandedHistoryIds.add(item.id);
        lastRenderedHistoryKey = '';
        renderAuditHistoryEntries();
        for (const item of visible) {
            if (item.text_omitted) ensureHistoryDetailLoaded(item);
        }
    }

    function setHistorySourceFilter(sourceName) {
        historySourceFilter = sourceName || 'all';
        historyPage = 1;
        lastRenderedHistoryKey = '';
        for (const key of ['all', 'proxy', 'compile']) {
            const btn = document.getElementById(`historySource-${key}`);
            if (btn) {
                const active = key === historySourceFilter;
                btn.classList.toggle('active', active);
                btn.setAttribute('aria-pressed', String(active));
            }
        }
        loadAuditHistory();
    }

    function onHistoryFilterChange() {
        historyPage = 1;
        lastRenderedHistoryKey = '';
        loadAuditHistory();
    }

    function onHistorySearchInput() {
        historyPage = 1;
        lastRenderedHistoryKey = '';
        if (historySearchTimer && typeof clearTimeout === 'function') {
            clearTimeout(historySearchTimer);
        }
        historySearchTimer = setTimeout(() => {
            historySearchTimer = null;
            loadAuditHistory();
        }, 220);
    }

    function setHistoryPage(page) {
        const next = Math.max(1, Number.parseInt(page, 10) || 1);
        if (next === historyPage) return;
        historyPage = next;
        lastRenderedHistoryKey = '';
        loadAuditHistory();
    }

    function setHistoryPageSize(size) {
        const parsed = Math.min(100, Math.max(1, Number.parseInt(size, 10) || HISTORY_DEFAULT_PAGE_SIZE));
        if (parsed === historyPageSize) return;
        historyPageSize = parsed;
        historyPage = 1;
        lastRenderedHistoryKey = '';
        loadAuditHistory();
    }

    function readHistoryFilterValues() {
        const range = document.getElementById('historyRangeSelect')?.value || 'all';
        const protocol = document.getElementById('historyProtocolSelect')?.value || 'all';
        const decision = document.getElementById('historyDecisionSelect')?.value || 'all';
        const query = (document.getElementById('historySearchInput')?.value || '').trim();
        return { source: historySourceFilter || 'all', range, protocol, decision, query };
    }

    function buildAuditHistoryQueryURL(opts = {}) {
        const filters = readHistoryFilterValues();
        const summary = opts.summary !== false;
        const page = opts.page || historyPage;
        const pageSize = opts.pageSize || historyPageSize;
        const parts = [
            `page=${encodeURIComponent(String(page))}`,
            `page_size=${encodeURIComponent(String(pageSize))}`,
            `source=${encodeURIComponent(filters.source)}`,
            `decision=${encodeURIComponent(filters.decision)}`,
            `protocol=${encodeURIComponent(filters.protocol)}`,
            `range=${encodeURIComponent(filters.range)}`
        ];
        if (summary) parts.unshift('view=summary');
        if (filters.query) parts.push(`q=${encodeURIComponent(filters.query)}`);
        return `/api/history?${parts.join('&')}`;
    }

    function buildHistoryDiagnosticReport(item) {
        const counts = proxyLogCharCounts(item);
        return [
            '### Babel Persistent Audit Record',
            `- Record ID: ${item.id || ''}`,
            `- Created At: ${item.created_at || item.timestamp || ''}`,
            `- Source: ${item.source || 'proxy'}`,
            `- Protocol: ${item.protocol || ''}`,
            `- Role / Block: ${redactDiagnosticText(item.role || '')}`,
            `- Decision: ${item.decision || ''}`,
            `- Upstream Status: ${Number.isFinite(item.upstream_status) && item.upstream_status > 0 ? item.upstream_status : 'N/A'}`,
            `- Reason: ${redactDiagnosticText(item.reason || '')}`,
            `- Ratio: ${item.ratio || 'N/A'}`,
            `- Chars: ${counts.origChars} -> ${counts.compChars}`,
            `- Validation Method: ${item.validation_method || 'none'}`,
            `- Strategy: ${item.strategy || 'N/A'} | Elapsed: ${Number.isFinite(item.elapsed_ms) ? item.elapsed_ms + 'ms' : 'N/A'}`,
            `- Cache Hit: ${Boolean(item.cache_hit)} | Server Redacted: ${Boolean(item.redacted)} | Body Evicted: ${Boolean(item.body_evicted)}`,
            '',
            '#### Original (always redacted)',
            '```text',
            truncateDiagnosticSnippet(item.original || '', 1200),
            '```',
            '',
            '#### Processed / Output Candidate (always redacted)',
            '```text',
            truncateDiagnosticSnippet(item.compiled || '', 1200),
            '```'
        ].join('\n');
    }

    async function copyHistoryDiagnostic(item, btn) {
        let target = resolveHistoryDetail(item) || item;
        if (item?.text_omitted && !historyDetailCache.has(item.id)) {
            try {
                const fetched = await fetchAuditHistoryDetail(item.id);
                if (fetched) target = fetched;
            } catch (e) {}
        }
        await copyTextWithFeedback(buildHistoryDiagnosticReport(target), btn, '复制脱敏审计');
    }

    function sanitizeHistoryExportEntry(item) {
        return {
            id: item.id || '',
            created_at: item.created_at || '',
            timestamp: item.timestamp || '',
            source: item.source || 'proxy',
            protocol: item.protocol || '',
            dialect: item.dialect || '',
            domains: Array.isArray(item.domains) ? item.domains.slice() : [],
            role: redactDiagnosticText(item.role || ''),
            decision: item.decision || '',
            upstream_status: Number.isFinite(item.upstream_status) && item.upstream_status > 0 ? item.upstream_status : null,
            elapsed_ms: Number.isFinite(item.elapsed_ms) ? item.elapsed_ms : null,
            strategy: item.strategy || '',
            cache_hit: Boolean(item.cache_hit),
            redacted: Boolean(item.redacted),
            ratio: item.ratio || '',
            validation_method: item.validation_method || '',
            original_tokens: Number.isFinite(item.original_tokens) && item.original_tokens > 0 ? item.original_tokens : null,
            compiled_tokens: Number.isFinite(item.compiled_tokens) && item.compiled_tokens > 0 ? item.compiled_tokens : null,
            saved_tokens: Number.isFinite(item.saved_tokens) && item.saved_tokens > 0 ? item.saved_tokens : null,
            real_prompt_tokens: Number.isFinite(item.real_prompt_tokens) && item.real_prompt_tokens > 0 ? item.real_prompt_tokens : null,
            upstream_cached_tokens: Number.isFinite(item.upstream_cached_tokens) && item.upstream_cached_tokens > 0 ? item.upstream_cached_tokens : null,
            upstream_cache_creation_tokens: Number.isFinite(item.upstream_cache_creation_tokens) && item.upstream_cache_creation_tokens > 0 ? item.upstream_cache_creation_tokens : null,
            est_orig_tokens: Number.isFinite(item.est_orig_tokens) && item.est_orig_tokens > 0 ? item.est_orig_tokens : null,
            real_billing_ratio: item.real_billing_ratio || '',
            measurement_kind: item.measurement_kind || '',
            measurement_encoding: item.measurement_encoding || '',
            original_chars: Number.isFinite(item.original_chars) && item.original_chars > 0 ? item.original_chars : String(item.original || '').length,
            compiled_chars: Number.isFinite(item.compiled_chars) && item.compiled_chars > 0 ? item.compiled_chars : String(item.compiled || '').length,
            body_evicted: Boolean(item.body_evicted),
            reason: redactDiagnosticText(item.reason || ''),
            original: redactDiagnosticText(item.original || ''),
            compiled: redactDiagnosticText(item.compiled || '')
        };
    }

    function formatAuditHistoryExport(format, safeEntries, summaryOverride, storageOverride) {
        const stamp = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
        if (format === 'csv') {
            const cols = [
                'id', 'created_at', 'source', 'protocol', 'role', 'decision', 'upstream_status', 'elapsed_ms',
                'strategy', 'cache_hit', 'redacted', 'ratio', 'validation_method', 'saved_tokens',
                'real_prompt_tokens', 'upstream_cached_tokens', 'original_chars', 'compiled_chars', 'body_evicted',
                'domains', 'reason', 'original', 'compiled'
            ];
            const rows = [cols.join(',')];
            for (const item of safeEntries) {
                rows.push(cols.map(c => escapeCSVCell(c === 'domains' ? (item.domains || []).join('|') : item[c])).join(','));
            }
            return {
                filename: `babel-audit-history-${stamp}.csv`,
                mimeType: 'text/csv;charset=utf-8',
                count: safeEntries.length,
                content: rows.join('\n')
            };
        }
        return {
            filename: `babel-audit-history-${stamp}.json`,
            mimeType: 'application/json;charset=utf-8',
            count: safeEntries.length,
            content: JSON.stringify({
                exported_at: new Date().toISOString(),
                filters: readHistoryFilterValues(),
                summary: summaryOverride || latestAuditHistorySummary || {},
                storage: storageOverride || latestAuditHistoryStorage || {},
                entries: safeEntries
            }, null, 2)
        };
    }

    function buildAuditHistoryExport(format, entriesOverride) {
        const sourceEntries = Array.isArray(entriesOverride) ? entriesOverride : (latestAuditHistoryEntries || []);
        const safeEntries = sourceEntries.map(sanitizeHistoryExportEntry);
        return formatAuditHistoryExport(format, safeEntries);
    }

    async function exportAuditHistory(format) {
        const hint = document.getElementById('historySaveHint');
        const fmt = format === 'csv' ? 'csv' : 'json';
        const setProgress = (done, total) => {
            if (!hint) return;
            hint.style.color = 'var(--text-2)';
            hint.textContent = `正在导出历史审计记录 (${done}/${total})...`;
        };
        try {
            let safeEntries = [];
            let exportSummary = latestAuditHistorySummary || {};
            let exportStorage = latestAuditHistoryStorage || {};
            let capped = false;
            const firstPayload = await fetchJSON(buildAuditHistoryQueryURL({ summary: false, page: 1, pageSize: HISTORY_EXPORT_BATCH_SIZE }));
            if (Array.isArray(firstPayload?.entries)) {
                exportSummary = firstPayload.summary || exportSummary;
                exportStorage = firstPayload.storage || exportStorage;
                const filteredTotal = Number(firstPayload?.pagination?.filtered_total ?? latestAuditHistoryPagination?.filtered_total ?? firstPayload.entries.length) || firstPayload.entries.length;
                const maxPages = Math.ceil(HISTORY_EXPORT_MAX_RECORDS / HISTORY_EXPORT_BATCH_SIZE);
                const totalPages = Math.min(Math.max(1, Number(firstPayload?.pagination?.total_pages) || 1), maxPages);
                const targetTotal = Math.min(filteredTotal, HISTORY_EXPORT_MAX_RECORDS);
                const seenIds = new Set();
                const firstBatch = await sanitizeRecordsInBatches(firstPayload.entries, sanitizeHistoryExportEntry, HISTORY_EXPORT_BATCH_SIZE, HISTORY_EXPORT_MAX_RECORDS, null, seenIds);
                safeEntries.push(...firstBatch);
                for (let page = 2; page <= totalPages && safeEntries.length < HISTORY_EXPORT_MAX_RECORDS; page++) {
                    setProgress(safeEntries.length, targetTotal);
                    await yieldExportTurn();
                    const nextPayload = await fetchJSON(buildAuditHistoryQueryURL({ summary: false, page, pageSize: HISTORY_EXPORT_BATCH_SIZE }));
                    const rawBatch = Array.isArray(nextPayload?.entries) ? nextPayload.entries : [];
                    if (!rawBatch.length) break;
                    const remaining = HISTORY_EXPORT_MAX_RECORDS - safeEntries.length;
                    const batch = await sanitizeRecordsInBatches(rawBatch, sanitizeHistoryExportEntry, HISTORY_EXPORT_BATCH_SIZE, remaining, null, seenIds);
                    safeEntries.push(...batch);
                }
                capped = filteredTotal > HISTORY_EXPORT_MAX_RECORDS && safeEntries.length >= HISTORY_EXPORT_MAX_RECORDS;
            } else {
                const source = latestAuditHistoryEntries || [];
                capped = source.length > HISTORY_EXPORT_MAX_RECORDS;
                safeEntries = await sanitizeRecordsInBatches(source, sanitizeHistoryExportEntry, HISTORY_EXPORT_BATCH_SIZE, HISTORY_EXPORT_MAX_RECORDS, source.length > HISTORY_EXPORT_BATCH_SIZE ? setProgress : null);
            }
            const payload = formatAuditHistoryExport(fmt, safeEntries, exportSummary, exportStorage);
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
                hint.textContent = `已导出 ${payload.count} 条历史审计记录 (${payload.filename})${capped ? `（已达单次导出上限 ${HISTORY_EXPORT_MAX_RECORDS} 条）` : ''}`;
            }
        } catch (e) {
            if (hint) {
                hint.style.color = 'var(--rose)';
                hint.textContent = `导出历史审计记录失败：${e.message || '浏览器不支持'}`;
            }
        }
    }

    function renderHistorySummary(summary, storage) {
        latestAuditHistorySummary = summary || latestAuditHistorySummary;
        latestAuditHistoryStorage = storage || latestAuditHistoryStorage;
        const bar = document.getElementById('historySummaryBar');
        if (!bar) return;

        const s = latestAuditHistorySummary;
        const st = latestAuditHistoryStorage;
        if (!s && !st) {
            if (bar.dataset.view !== 'empty') {
                bar.innerHTML = '';
                bar.dataset.view = 'empty';
            }
            bar.classList.add('hidden');
            lastRenderedHistorySummaryKey = 'empty';
            return;
        }
        const renderKey = JSON.stringify([s || null, st || null]);
        if (bar.dataset.view === 'summary' && renderKey === lastRenderedHistorySummaryKey) {
            return;
        }
        bar.innerHTML = '';
        bar.dataset.view = 'summary';
        lastRenderedHistorySummaryKey = renderKey;
        bar.classList.remove('hidden');

        const fmtNum = n => (Number(n) || 0).toLocaleString('en-US');
        const makeCard = (label, valueText, tone, subLines, isPrimary = false) => {
            const card = document.createElement('div');
            card.className = isPrimary ? 'proxy-kpi-card is-primary' : 'proxy-kpi-card';
            const lbl = document.createElement('div');
            lbl.className = 'proxy-kpi-label';
            lbl.textContent = label;
            const val = document.createElement('div');
            val.className = 'proxy-kpi-value' + (tone ? ` ${tone}` : '');
            val.textContent = valueText;
            card.appendChild(lbl);
            card.appendChild(val);
            if (subLines.length) {
                const sub = document.createElement('div');
                sub.className = 'proxy-kpi-sub';
                subLines.forEach(item => {
                    const line = document.createElement('div');
                    line.className = 'proxy-kpi-sub-line' + (item.tone ? ` ${item.tone}` : '');
                    line.textContent = item.text;
                    sub.appendChild(line);
                });
                card.appendChild(sub);
            }
            return card;
        };

        const grid = document.createElement('div');
        grid.className = 'proxy-kpi-grid';

        const total = Number(s?.total) || 0;
        const proxyCount = Number(s?.proxy_count) || 0;
        const compileCount = Number(s?.compile_count) || 0;
        grid.appendChild(makeCard(
            '匹配记录',
            fmtNum(total),
            total > 0 ? 'is-accent' : '',
            [
                { text: `代理 ${fmtNum(proxyCount)} · 编译台 ${fmtNum(compileCount)}` },
                { text: `保留窗口 ${Number(s?.retention_days || st?.retention_days || 30)} 天` }
            ],
            true
        ));

        const adopted = Number(s?.adopted_count) || 0;
        const localCount = Number(s?.local_count) || 0;
        const dryCount = Number(s?.dry_run_count) || 0;
        const savedTok = Number(s?.saved_tokens) || 0;
        const origTok = Number(s?.orig_tokens) || 0;
        const savePct = origTok > 0 && savedTok > 0 ? Math.round((savedTok / origTok) * 100) : 0;
        grid.appendChild(makeCard(
            '采纳与节省',
            savedTok > 0 ? `${fmtNum(savedTok)} tok` : fmtNum(adopted + localCount),
            savedTok > 0 || adopted + localCount > 0 ? 'is-ok' : '',
            [
                { text: `采纳 ${fmtNum(adopted)} · 本地无损 ${fmtNum(localCount)}${dryCount > 0 ? ` · Dry ${fmtNum(dryCount)}` : ''}` },
                { text: origTok > 0 ? `样本 ${fmtNum(origTok)} tok (${savePct > 0 ? `-${savePct}%` : '0%'})` : '含所有已保存历史压缩决策' }
            ]
        ));

        const errCount = Number(s?.error_count) || 0;
        const failCount = Number(s?.failed_count) || 0;
        const issues = errCount + failCount;
        grid.appendChild(makeCard(
            '异常与失败',
            issues > 0 ? fmtNum(issues) : '0',
            issues > 0 ? 'is-danger' : 'is-ok',
            [
                { text: `上游异常/取消 ${fmtNum(errCount)}`, tone: errCount > 0 ? 'is-danger' : '' },
                { text: `编译失败 ${fmtNum(failCount)}`, tone: failCount > 0 ? 'is-warn' : '' }
            ]
        ));

        const uniqueBytes = Number(st?.unique_bytes) || 0;
        const maxBytes = Number(st?.max_bytes) || 0;
        const dedupSaved = Number(st?.dedup_saved_bytes) || 0;
        const entriesCount = Number(st?.entries) || 0;
        const maxEntries = Number(st?.max_entries) || 2000;
        grid.appendChild(makeCard(
            '磁盘与去重',
            formatCompactBytes(uniqueBytes),
            '',
            [
                { text: `条目 ${fmtNum(entriesCount)}/${fmtNum(maxEntries)} · 上限 ${formatCompactBytes(maxBytes)}` },
                { text: dedupSaved > 0 ? `SHA-256 去重省 ${formatCompactBytes(dedupSaved)}` : '按内容寻址去重持久化 (0600)' }
            ]
        ));

        bar.appendChild(grid);
    }

    function renderHistoryPaginationBar(totalEntries, filteredTotal, currentPage, totalPages) {
        const bar = document.getElementById('historyPaginationBar');
        if (!bar) return;
        if (!totalEntries && !filteredTotal) {
            if (bar.dataset.view !== 'empty') {
                bar.innerHTML = '';
                bar.dataset.view = 'empty';
            }
            bar.classList.add('hidden');
            lastRenderedHistoryPaginationKey = 'empty';
            return;
        }
        const renderKey = JSON.stringify([totalEntries, filteredTotal, currentPage, totalPages, historyPageSize, latestAuditHistoryStorage || null]);
        if (bar.dataset.view === 'pagination' && renderKey === lastRenderedHistoryPaginationKey) {
            return;
        }
        bar.classList.remove('hidden');
        bar.innerHTML = '';
        bar.dataset.view = 'pagination';
        lastRenderedHistoryPaginationKey = renderKey;

        const meta = document.createElement('div');
        meta.className = 'log-pagination-meta';
        const parts = [`第 ${currentPage} / ${totalPages} 页 · 匹配 ${filteredTotal} 条（库内共 ${totalEntries} 条）`];
        if (latestAuditHistoryStorage) {
            const st = latestAuditHistoryStorage;
            let stText = `去重池 ${formatCompactBytes(st.unique_bytes)} / ${formatCompactBytes(st.max_bytes)}`;
            if ((st.dedup_saved_bytes || 0) > 0) {
                stText += `（省 ${formatCompactBytes(st.dedup_saved_bytes)}）`;
            }
            if ((st.evicted_bodies || 0) > 0) {
                stText += ` · 已回收旧全文 ${st.evicted_bodies} 条`;
            }
            parts.push(stText);
        }
        meta.textContent = parts.join(' | ');
        bar.appendChild(meta);

        const controls = document.createElement('div');
        controls.className = 'log-pagination-controls';

        const sizeSelect = document.createElement('select');
        sizeSelect.className = 'input input-sm log-page-size-select';
        sizeSelect.setAttribute('aria-label', '历史每页条数');
        for (const sz of [10, 20, 50]) {
            const opt = document.createElement('option');
            opt.value = String(sz);
            opt.textContent = `每页 ${sz} 条`;
            opt.selected = sz === historyPageSize;
            sizeSelect.appendChild(opt);
        }
        sizeSelect.value = String(historyPageSize);
        sizeSelect.onchange = () => setHistoryPageSize(sizeSelect.value);
        controls.appendChild(sizeSelect);

        const addPageBtn = (label, targetPage, disabled) => {
            const btn = document.createElement('button');
            btn.type = 'button';
            btn.className = 'btn btn-xs btn-ghost';
            btn.textContent = label;
            btn.disabled = disabled;
            btn.onclick = () => setHistoryPage(targetPage);
            controls.appendChild(btn);
        };
        addPageBtn('首页', 1, currentPage <= 1);
        addPageBtn('上一页', currentPage - 1, currentPage <= 1);
        addPageBtn('下一页', currentPage + 1, currentPage >= totalPages);
        addPageBtn('末页', totalPages, currentPage >= totalPages);

        bar.appendChild(controls);
    }

    function renderAuditHistoryEntries() {
        const container = document.getElementById('historyContainer');
        if (!container) return;

        const pagination = latestAuditHistoryPagination || {};
        const total = Number(pagination.total_entries) || 0;
        const filteredTotal = Number(pagination.filtered_total) || latestAuditHistoryEntries.length;
        const totalPages = Math.max(1, Number(pagination.total_pages) || 1);
        const currentPage = Math.min(Math.max(1, Number(pagination.page) || 1), totalPages);
        historyPage = currentPage;

        const countEl = document.getElementById('historyFilterCount');
        const toggleAllBtn = document.getElementById('toggleAllHistoryBtn');
        const visible = latestAuditHistoryEntries.slice();
        pruneExpandedEntryState(expandedHistoryIds, expandedHistoryCols, visible);

        if (countEl) {
            if (!total && !filteredTotal) {
                countEl.textContent = '';
            } else {
                countEl.textContent = filteredTotal === total ? `共 ${total} 条` : `显示 ${filteredTotal} / ${total} 条`;
            }
        }
        if (toggleAllBtn) {
            if (visible.length > 0) {
                toggleAllBtn.classList.remove('hidden');
                const allExpanded = visible.every(item => expandedHistoryIds.has(item.id));
                toggleAllBtn.textContent = allExpanded ? '收起本页' : '展开本页';
            } else {
                toggleAllBtn.classList.add('hidden');
            }
        }
        renderHistoryPaginationBar(total, filteredTotal, currentPage, totalPages);

        const filters = readHistoryFilterValues();
        const renderKey = [
            filters.source,
            filters.range,
            filters.protocol,
            filters.decision,
            filters.query,
            currentPage,
            historyPageSize,
            total,
            filteredTotal,
            visible.map(item => {
                const expanded = expandedHistoryIds.has(item.id) ? '1' : '0';
                const loading = historyDetailLoading.has(item.id) ? '1' : '0';
                const cached = historyDetailCache.has(item.id) ? '1' : '0';
                const counts = proxyLogCharCounts(item);
                return `${item.id || ''}:${item.decision || ''}:${item.upstream_status || 0}:${item.real_prompt_tokens || 0}:${counts.origChars}:${counts.compChars}:${expanded}:${loading}:${cached}`;
            }).join('|')
        ].join('##');

        if (container.dataset.view === 'history' && renderKey === lastRenderedHistoryKey) {
            return;
        }
        container.innerHTML = '';
        container.dataset.view = 'history';
        lastRenderedHistoryKey = renderKey;

        if (!visible.length) {
            const emptyCard = document.createElement('div');
            emptyCard.className = 'glass-card empty-state';
            emptyCard.textContent = total === 0
                ? '暂无持久化审计记录。通过透明代理发送请求或使用编译台压缩后，脱敏记录会自动写入本地审计库（默认保留 30 天）。'
                : '没有符合当前时间范围、来源、协议或关键词的审计记录。';
            container.appendChild(emptyCard);
            return;
        }

        function attachBoundedHistoryText(headEl, bodyEl, text, colKey) {
            const full = String(text || '');
            if (full.length <= HISTORY_PREVIEW_CHARS) {
                bodyEl.textContent = full;
                return;
            }
            const toggleBtn = document.createElement('button');
            toggleBtn.type = 'button';
            toggleBtn.className = 'link-btn';
            toggleBtn.style.marginLeft = '8px';
            const applyState = () => {
                const expanded = expandedHistoryCols.has(colKey);
                bodyEl.textContent = expanded
                    ? full
                    : `${full.slice(0, HISTORY_PREVIEW_CHARS)}\n...（已折叠预览，共 ${full.length} 字符）`;
                toggleBtn.textContent = expanded ? '收起全文' : `展开全文 (${full.length} 字)`;
            };
            toggleBtn.onclick = () => {
                if (expandedHistoryCols.has(colKey)) expandedHistoryCols.delete(colKey);
                else expandedHistoryCols.add(colKey);
                applyState();
            };
            applyState();
            headEl.appendChild(toggleBtn);
        }

        visible.forEach(item => {
            const isExpanded = expandedHistoryIds.has(item.id);
            const card = document.createElement('div');
            card.className = isExpanded ? 'glass-card log-card is-expanded' : 'glass-card log-card';

            const adopted = item.decision === 'adopted';
            const localFast = item.decision === 'local_fast';
            const dryRunWouldAdopt = item.decision === 'dry_run_would_adopt';
            const keptOriginal = item.decision === 'kept_original';
            const upstreamError = item.decision === 'upstream_error';
            const budgetTimeout = item.decision === 'budget_timeout';
            const canceled = item.decision === 'canceled';
            const failed = item.decision === 'failed';
            const bypass = item.decision === 'bypass';
            const oversize = item.decision === 'oversize';

            const decisionText = adopted ? (item.source === 'compile' ? '编译通过' : '已采用候选')
                : localFast ? '本地无损压缩'
                : dryRunWouldAdopt ? 'Dry-Run 可省'
                : upstreamError ? '上游错误'
                : budgetTimeout ? '预算回退原文'
                : canceled ? '请求已取消'
                : failed ? '编译失败'
                : bypass ? '旁路直通'
                : oversize ? '大包直通'
                : keptOriginal ? '已保留原文'
                : '决策未提供';
            const decisionClass = (adopted || localFast) ? 'log-badge is-ok'
                : (dryRunWouldAdopt || budgetTimeout) ? 'log-badge is-warn'
                : (upstreamError || canceled || failed) ? 'log-badge is-danger'
                : 'log-badge is-muted';

            const header = document.createElement('div');
            header.className = 'log-row-main';

            const primary = document.createElement('div');
            primary.className = 'log-row-primary';

            const tsEl = document.createElement('span');
            tsEl.className = 'log-time';
            tsEl.textContent = item.timestamp || item.created_at || '';
            if (item.created_at) tsEl.title = item.created_at;
            primary.appendChild(tsEl);

            const srcEl = document.createElement('span');
            srcEl.className = item.source === 'compile' ? 'log-source-tag is-compile' : 'log-source-tag is-proxy';
            srcEl.textContent = item.source === 'compile' ? '编译台' : '透明代理';
            primary.appendChild(srcEl);

            const decEl = document.createElement('span');
            decEl.className = decisionClass;
            decEl.textContent = decisionText;
            primary.appendChild(decEl);

            if (item.role) {
                const roleEl = document.createElement('span');
                roleEl.className = (item.role || '').startsWith('tool:') ? 'log-role is-tool' : 'log-role';
                roleEl.textContent = item.role;
                primary.appendChild(roleEl);
            }

            if (item.protocol) {
                const protoLabel = item.protocol === 'anthropic' ? 'ANTHROPIC'
                    : item.protocol === 'gemini' ? 'GEMINI'
                    : (item.protocol === 'compiler' || item.protocol === 'compile') ? 'COMPILER'
                    : 'OPENAI';
                const protoEl = document.createElement('span');
                protoEl.className = 'log-proto';
                protoEl.textContent = protoLabel;
                primary.appendChild(protoEl);
            }

            if (Number.isFinite(item.upstream_status) && item.upstream_status > 0) {
                const httpEl = document.createElement('span');
                httpEl.className = item.upstream_status >= 400 ? 'log-http is-danger' : 'log-http';
                httpEl.textContent = `HTTP ${item.upstream_status}`;
                primary.appendChild(httpEl);
            }
            if (item.cache_hit) {
                const cacheEl = document.createElement('span');
                cacheEl.className = 'log-cache-hit';
                cacheEl.textContent = 'CACHE HIT';
                primary.appendChild(cacheEl);
            }
            if (item.redacted) {
                const redEl = document.createElement('span');
                redEl.className = 'log-redacted';
                redEl.textContent = '已脱敏';
                primary.appendChild(redEl);
            }
            header.appendChild(primary);

            const actions = document.createElement('div');
            actions.className = 'log-row-right';

            const measurement = formatProxyMeasurement(item);
            if (measurement) {
                const measEl = document.createElement('span');
                measEl.className = 'log-metric-chip is-info';
                measEl.textContent = measurement;
                actions.appendChild(measEl);
            } else if ((item.saved_tokens || 0) > 0 && (item.original_tokens || 0) > 0) {
                const pct = Math.round((item.saved_tokens / item.original_tokens) * 100);
                const tokEl = document.createElement('span');
                tokEl.className = 'log-metric-chip is-info';
                tokEl.textContent = `-${item.saved_tokens} tok (-${pct}%)`;
                actions.appendChild(tokEl);
            }

            const effectiveElapsed = Number.isFinite(item.elapsed_ms) && item.elapsed_ms >= 0
                ? item.elapsed_ms
                : (['local_fast', 'cached'].includes(item.strategy) || item.decision === 'local_fast') ? 0 : null;
            if (effectiveElapsed !== null) {
                const elEl = document.createElement('span');
                elEl.className = effectiveElapsed <= 2000 ? 'log-elapsed is-ok' : 'log-elapsed is-warn';
                elEl.textContent = `耗时 ${effectiveElapsed}ms`;
                actions.appendChild(elEl);
            }

            const expandBtn = document.createElement('button');
            expandBtn.type = 'button';
            expandBtn.className = 'btn btn-xs btn-ghost';
            expandBtn.textContent = isExpanded ? '收起对比' : '展开对比';
            expandBtn.setAttribute('aria-expanded', String(isExpanded));
            expandBtn.onclick = () => toggleHistoryEntryExpand(item);
            actions.appendChild(expandBtn);

            const diagBtn = document.createElement('button');
            diagBtn.type = 'button';
            diagBtn.className = 'btn btn-xs btn-ghost';
            diagBtn.textContent = '复制脱敏审计';
            diagBtn.onclick = () => copyHistoryDiagnostic(item, diagBtn);
            actions.appendChild(diagBtn);

            header.appendChild(actions);

            const rightHeader = historyRightHeader(item);
            const { origChars, compChars } = proxyLogCharCounts(item);
            const summaryRow = document.createElement('div');
            summaryRow.className = 'log-row-sub';
            summaryRow.onclick = () => toggleHistoryEntryExpand(item);

            const reason = document.createElement('div');
            reason.className = 'log-reason';
            reason.textContent = item.reason || '已记录历史处理结果。';
            summaryRow.appendChild(reason);

            const metaParts = [rightHeader];
            if (origChars || compChars) metaParts.push(`${origChars}->${compChars} 字`);
            const validationLabel = { blind_read: '盲读对照', llm_compare: '模型对照', local_checks: '本地检查', local_fast: '本地快路径', local_distill: '结构化蒸馏', cached: '缓存校验', none: '未执行校验' }[item.validation_method];
            if (validationLabel) metaParts.push(`校验：${validationLabel}`);
            if (item.dialect) metaParts.push(item.dialect);
            if (Array.isArray(item.domains) && item.domains.length) metaParts.push(`领域：${item.domains.join(' · ')}`);
            const usage = formatProxyUsage(item);
            if (usage) metaParts.push(usage);
            if (item.body_evicted) metaParts.push('旧全文已回收');
            if (item.id) metaParts.push(`#${item.id}`);

            const summaryMeta = document.createElement('div');
            summaryMeta.className = 'log-summary-meta';
            summaryMeta.textContent = metaParts.join(' · ');
            summaryRow.appendChild(summaryMeta);

            card.appendChild(header);
            card.appendChild(summaryRow);

            if (isExpanded) {
                const detail = resolveHistoryDetail(item);
                if (!detail || historyDetailLoading.has(item.id)) {
                    const loadingBox = document.createElement('div');
                    loadingBox.className = 'log-diff-loading';
                    loadingBox.textContent = '正在按需加载历史原文与处理后对比...';
                    card.appendChild(loadingBox);
                } else if (detail._loadError) {
                    const errBox = document.createElement('div');
                    errBox.className = 'log-diff-loading';
                    errBox.textContent = `无法加载历史对比：${detail._loadError}`;
                    card.appendChild(errBox);
                } else {
                    const grid = document.createElement('div');
                    grid.className = 'log-diff';

                    const left = document.createElement('div');
                    left.className = 'log-col';
                    const leftHead = document.createElement('div');
                    leftHead.className = 'log-col-head';
                    const leftTitle = document.createElement('span');
                    leftTitle.textContent = `原文 (${origChars} 字)`;
                    leftHead.appendChild(leftTitle);
                    const leftBody = document.createElement('pre');
                    leftBody.className = 'log-col-body';
                    attachBoundedHistoryText(leftHead, leftBody, detail.original || '', `${item.id || ''}:orig`);
                    left.appendChild(leftHead);
                    left.appendChild(leftBody);

                    const right = document.createElement('div');
                    right.className = 'log-col';
                    const rightHead = document.createElement('div');
                    rightHead.className = 'log-col-head';
                    const rightTitle = document.createElement('span');
                    rightTitle.textContent = `${rightHeader} (${compChars} 字)`;
                    rightHead.appendChild(rightTitle);
                    const rightBody = document.createElement('pre');
                    rightBody.className = 'log-col-body';
                    attachBoundedHistoryText(rightHead, rightBody, detail.compiled || '', `${item.id || ''}:comp`);
                    right.appendChild(rightHead);
                    right.appendChild(rightBody);

                    grid.appendChild(left);
                    grid.appendChild(right);
                    card.appendChild(grid);
                }
            }
            container.appendChild(card);
        });
    }

    async function loadAuditHistory() {
        const reqSeq = ++loadHistoryRequestSeq;
        if (loadHistoryAbortController) loadHistoryAbortController.abort();
        const controller = typeof AbortController === 'function' ? new AbortController() : null;
        loadHistoryAbortController = controller;
        try {
            const payload = await fetchJSON(
                buildAuditHistoryQueryURL(),
                controller ? { signal: controller.signal } : {}
            );
            if (reqSeq !== loadHistoryRequestSeq) return;
            const entries = Array.isArray(payload?.entries) ? payload.entries : [];
            latestAuditHistoryPagination = payload?.pagination || null;
            latestAuditHistorySummary = payload?.summary || null;
            latestAuditHistoryStorage = payload?.storage || null;
            latestAuditHistoryEntries = entries;

            renderHistorySummary(latestAuditHistorySummary, latestAuditHistoryStorage);
            const errBox = document.getElementById('historyError');
            if (errBox) errBox.classList.add('hidden');

            const badge = document.getElementById('historyCountBadge');
            const totalCount = Number(latestAuditHistoryPagination?.total_entries) || entries.length;
            if (badge) {
                if (totalCount > 0) {
                    badge.textContent = totalCount;
                    badge.classList.remove('hidden');
                } else {
                    badge.classList.add('hidden');
                }
            }

            renderAuditHistoryEntries();
        } catch (e) {
            if ((e && e.name === 'AbortError') || reqSeq !== loadHistoryRequestSeq) return;
            const errBox = document.getElementById('historyError');
            if (errBox) {
                errBox.textContent = `历史记录加载失败：${e.message || '请求异常'}`;
                errBox.classList.remove('hidden');
            }
        } finally {
            if (loadHistoryAbortController === controller) {
                loadHistoryAbortController = null;
            }
        }
    }

    async function clearAuditHistoryLogs() {
        if (typeof confirm === 'function' && !confirm('确定清空本地持久化历史审计记录？清空后无法恢复。')) return;
        loadHistoryRequestSeq++;
        if (loadHistoryAbortController) {
            loadHistoryAbortController.abort();
            loadHistoryAbortController = null;
        }
        const hint = document.getElementById('historySaveHint');
        try {
            await fetchJSON('/api/history', { method: 'DELETE', headers: { 'Content-Type': 'application/json' } });
            historyPage = 1;
            lastRenderedHistoryKey = '';
            lastRenderedHistorySummaryKey = '';
            lastRenderedHistoryPaginationKey = '';
            expandedHistoryIds.clear();
            expandedHistoryCols.clear();
            historyDetailCache.clear();
            historyDetailLoading.clear();
            if (hint) {
                hint.style.color = 'var(--emerald-light)';
                hint.textContent = '已清空本地持久化历史审计记录';
            }
            await loadAuditHistory();
        } catch (e) {
            const errBox = document.getElementById('historyError');
            if (errBox) {
                errBox.textContent = `清空历史记录失败：${e.message || '请求异常'}`;
                errBox.classList.remove('hidden');
            }
        }
    }
