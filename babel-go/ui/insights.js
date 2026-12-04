    // ==================== 节省看板（1h / 24h / 7d SVG 可视化） ====================
    let insightsRange = '24h';
    let insightsChartMode = 'cumulative';
    let lastInsightsData = null;
    let insightsRequestSeq = 0;
    let insightsRefreshTimer = null;
    const INSIGHTS_RANGE_LABEL = { '1h': '近 1 小时', '24h': '近 24 小时', '7d': '近 7 天' };

    function formatTokenCount(n) {
        const val = Number(n) || 0;
        if (val >= 1e6) return `${(val / 1e6).toFixed(1)}M`;
        if (val >= 1e3) return `${(val / 1e3).toFixed(1)}k`;
        return String(Math.round(val));
    }

    function formatTokenExact(n) {
        return String(Math.round(Number(n) || 0)).replace(/\B(?=(\d{3})+(?!\d))/g, ',');
    }

    function niceAxisCeiling(maxVal) {
        if (!Number.isFinite(maxVal) || maxVal <= 0) return 10;
        const exp = Math.floor(Math.log10(maxVal));
        const base = Math.pow(10, exp);
        const frac = maxVal / base;
        for (const mult of [1, 2, 5, 10]) {
            if (frac <= mult) return mult * base;
        }
        return 10 * base;
    }

    function formatInsightsPointTime(unixSec, rangeKey, forTooltip) {
        const d = new Date((Number(unixSec) || 0) * 1000);
        const pad = v => String(v).padStart(2, '0');
        const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
        const h0 = `${pad(d.getHours())}:00`;
        const md = `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
        if (rangeKey === '1h') return hm;
        if (rangeKey === '24h') return forTooltip ? `${md} ${h0}` : h0;
        return forTooltip ? `${md} ${h0}` : md;
    }

    function syncInsightsRangeButtons() {
        for (const key of ['1h', '24h', '7d']) {
            const btn = document.getElementById(`insightsRange-${key}`);
            if (!btn) continue;
            const active = key === insightsRange;
            btn.classList.toggle('active', active);
            btn.setAttribute('aria-pressed', String(active));
        }
    }

    function setInsightsChartMode(mode) {
        if (mode !== 'cumulative' && mode !== 'detail') return;
        insightsChartMode = mode;
        for (const key of ['cumulative', 'detail']) {
            const btn = document.getElementById(`insightsMode-${key}`);
            if (!btn) continue;
            const active = key === insightsChartMode;
            btn.classList.toggle('active', active);
            btn.setAttribute('aria-pressed', String(active));
        }
        if (lastInsightsData) {
            renderSavingsChart(lastInsightsData);
        }
    }

    function renderSavingsFlow(data) {
        const t = data?.totals || {};
        const orig = Number(t.orig_tokens) || 0;
        const saved = Number(t.saved_tokens) || 0;
        const sent = Math.max(0, orig - saved);
        const pct = orig > 0 ? (saved / orig) * 100 : 0;
        const drSaved = Number(t.dry_run_saved) || 0;
        const rangeLabel = INSIGHTS_RANGE_LABEL[data?.range || insightsRange] || '近 24 小时';

        const headlineEl = document.getElementById('insightsFlowHeadline');
        const sentBarEl = document.getElementById('insightsFlowSent');
        const savedBarEl = document.getElementById('insightsFlowSaved');
        const sentLblEl = document.getElementById('insightsFlowSentLabel');
        const savedLblEl = document.getElementById('insightsFlowSavedLabel');
        const dryEl = document.getElementById('insightsFlowDryRun');

        if (orig > 0) {
            if (headlineEl) {
                headlineEl.textContent = `${rangeLabel}：原本要发送 ${formatTokenExact(orig)} tokens，实际只发送 ${formatTokenExact(sent)}，节省 ${formatTokenExact(saved)}（${pct.toFixed(1)}%）`;
            }
            const sentPct = Math.max(0, Math.min(100, (sent / orig) * 100));
            const savedPct = Math.max(0, 100 - sentPct);
            if (sentBarEl) sentBarEl.style.width = `${sentPct.toFixed(2)}%`;
            if (savedBarEl) savedBarEl.style.width = `${savedPct.toFixed(2)}%`;
            if (sentLblEl) sentLblEl.textContent = `实际发送 ${formatTokenExact(sent)}`;
            if (savedLblEl) savedLblEl.textContent = `节省 ${formatTokenExact(saved)}`;
        } else {
            if (headlineEl) headlineEl.textContent = `${rangeLabel}还没有实际节省记录`;
            if (sentBarEl) sentBarEl.style.width = '0%';
            if (savedBarEl) savedBarEl.style.width = '0%';
            if (sentLblEl) sentLblEl.textContent = '';
            if (savedLblEl) savedLblEl.textContent = '';
        }

        if (dryEl) {
            dryEl.textContent = drSaved > 0
                ? `另有 Dry-Run 测算潜在可省 ${formatTokenExact(drSaved)} tokens（未实际改写请求）`
                : '';
        }
    }

    function renderSavingsKpis(data) {
        const t = data?.totals || {};
        const set = (id, text) => {
            const el = document.getElementById(id);
            if (el) el.textContent = text;
        };
        const orig = Number(t.orig_tokens) || 0;
        const saved = Number(t.saved_tokens) || 0;
        const drOrig = Number(t.dry_run_orig) || 0;
        const drSaved = Number(t.dry_run_saved) || 0;
        const drPct = drOrig > 0 ? `${((drSaved / drOrig) * 100).toFixed(1)}%` : '—';

        set('insightsSavedTotal', formatTokenCount(saved));
        set('insightsOrigTotal', formatTokenCount(orig));
        set('insightsRatio', orig > 0 ? `${Number(t.ratio_pct || 0).toFixed(1)}%` : '—');
        set('insightsEvents', String(Number(t.events) || 0));
        set('insightsDryRun', `${formatTokenCount(drSaved)} (${drPct})`);
        set('insightsNote', data?.note || '');
        renderSavingsFlow(data);
    }

    function renderSavingsLegend(mode, hasDryRun) {
        const legend = document.getElementById('insightsLegend');
        if (!legend) return;
        legend.replaceChildren();
        const items = mode === 'cumulative'
            ? [{ cls: 'swatch-proxy', label: '实际节省（累计）' }]
            : [
                { cls: 'swatch-proxy', label: '代理实省' },
                { cls: 'swatch-compile', label: '编译台' }
            ];
        if (hasDryRun) {
            items.push({ cls: 'swatch-dryrun', label: 'Dry-Run 潜在（仅测算）' });
        }
        for (const it of items) {
            const span = document.createElement('span');
            span.className = 'legend-item';
            const swatch = document.createElement('span');
            swatch.className = `legend-swatch ${it.cls}`;
            span.appendChild(swatch);
            span.appendChild(document.createTextNode(it.label));
            legend.appendChild(span);
        }
    }

    function describeInsightsPoint(pt, cumSaved, rangeKey, stepSeconds) {
        const t0 = Number(pt?.t) || 0;
        const step = Number(stepSeconds) || 60;
        const title = `${formatInsightsPointTime(t0, rangeKey, true)} – ${formatInsightsPointTime(t0 + step, rangeKey, rangeKey === '1h')}`;
        const p = Number(pt?.proxy_saved) || 0;
        const c = Number(pt?.compile_saved) || 0;
        const saved = p + c;
        const orig = (Number(pt?.proxy_orig) || 0) + (Number(pt?.compile_orig) || 0);
        const dr = Number(pt?.dry_run_saved) || 0;
        const drOrig = Number(pt?.dry_run_orig) || 0;

        if (saved === 0 && dr === 0) {
            return [title, '该时段无节省记录', `累计节省 ${formatTokenExact(cumSaved)} tok`];
        }

        const lines = [title];
        if (saved > 0) {
            lines.push(`实际节省 ${formatTokenExact(saved)} tok（代理 ${formatTokenExact(p)} · 编译台 ${formatTokenExact(c)}）`);
            if (orig > 0) {
                const pct = (saved / orig) * 100;
                lines.push(`原始 ${formatTokenExact(orig)} → 实发 ${formatTokenExact(Math.max(0, orig - saved))} · 压缩 ${pct.toFixed(1)}%`);
            }
        }
        lines.push(`累计节省 ${formatTokenExact(cumSaved)} tok`);
        if (dr > 0) {
            const drSuffix = drOrig > 0 ? `（${((dr / drOrig) * 100).toFixed(1)}%）` : '';
            lines.push(`Dry-Run 潜在可省 ${formatTokenExact(dr)} tok${drSuffix}`);
        }
        return lines;
    }

    function svgEl(tag, attrs = {}) {
        const node = document.createElementNS('http://www.w3.org/2000/svg', tag);
        for (const [k, v] of Object.entries(attrs)) {
            node.setAttribute(k, String(v));
        }
        return node;
    }

    function renderSavingsChart(data) {
        lastInsightsData = data;
        const container = document.getElementById('insightsChart');
        const emptyEl = document.getElementById('insightsEmpty');
        const points = Array.isArray(data?.points) ? data.points : [];
        const hasDryRun = points.some(pt => (Number(pt.dry_run_saved) || 0) > 0);
        renderSavingsLegend(insightsChartMode, hasDryRun);

        if (!container) return;
        container.replaceChildren();

        const hasAnyData = points.some(pt =>
            ((Number(pt.proxy_saved) || 0) + (Number(pt.compile_saved) || 0) + (Number(pt.dry_run_saved) || 0)) > 0
        );
        if (!hasAnyData) {
            if (emptyEl) {
                emptyEl.textContent = '该时间段还没有节省记录：去「提示词编译」完成一次编译，或让客户端通过透明代理发起请求后再来看看。';
                emptyEl.classList.remove('hidden');
            }
            return;
        }
        if (emptyEl) emptyEl.classList.add('hidden');

        const W = 960;
        const H = 320;
        const pad = { left: 60, right: 24, top: 24, bottom: 40 };
        const plotW = W - pad.left - pad.right;
        const plotH = H - pad.top - pad.bottom;
        const baseBottom = pad.top + plotH;

        const cum = [];
        const dcum = [];
        let runReal = 0;
        let runDry = 0;
        let maxBucket = 0;
        let nonZeroCount = 0;
        for (const pt of points) {
            const realSaved = (Number(pt.proxy_saved) || 0) + (Number(pt.compile_saved) || 0);
            const drSaved = Number(pt.dry_run_saved) || 0;
            if (realSaved > 0 || drSaved > 0) nonZeroCount += 1;
            if (realSaved > maxBucket) maxBucket = realSaved;
            if (drSaved > maxBucket) maxBucket = drSaved;
            runReal += realSaved;
            runDry += drSaved;
            cum.push(runReal);
            dcum.push(runDry);
        }

        const isCum = insightsChartMode === 'cumulative';
        const rawMax = isCum
            ? Math.max(cum[cum.length - 1] || 0, dcum[dcum.length - 1] || 0)
            : maxBucket;
        const yMax = niceAxisCeiling(rawMax);

        const svg = svgEl('svg', { viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': '节省趋势图表' });

        const defs = svgEl('defs');
        const gradProxy = svgEl('linearGradient', { id: 'gradProxy', x1: '0', y1: '0', x2: '0', y2: '1' });
        gradProxy.appendChild(svgEl('stop', { offset: '0%', 'stop-color': '#b9a6ff' }));
        gradProxy.appendChild(svgEl('stop', { offset: '100%', 'stop-color': '#8f7bff' }));
        const gradCompile = svgEl('linearGradient', { id: 'gradCompile', x1: '0', y1: '0', x2: '0', y2: '1' });
        gradCompile.appendChild(svgEl('stop', { offset: '0%', 'stop-color': '#a8ecff' }));
        gradCompile.appendChild(svgEl('stop', { offset: '100%', 'stop-color': '#6fd6ff' }));
        const gradCumArea = svgEl('linearGradient', { id: 'gradCumArea', x1: '0', y1: '0', x2: '0', y2: '1' });
        gradCumArea.appendChild(svgEl('stop', { offset: '0%', 'stop-color': '#b9a6ff', 'stop-opacity': '0.35' }));
        gradCumArea.appendChild(svgEl('stop', { offset: '100%', 'stop-color': '#b9a6ff', 'stop-opacity': '0.02' }));
        defs.appendChild(gradProxy);
        defs.appendChild(gradCompile);
        defs.appendChild(gradCumArea);
        svg.appendChild(defs);

        // 5 条水平网格线与左侧刻度
        for (let i = 0; i <= 4; i++) {
            const frac = i / 4;
            const y = pad.top + plotH * (1 - frac);
            svg.appendChild(svgEl('line', {
                x1: pad.left, y1: y.toFixed(1), x2: W - pad.right, y2: y.toFixed(1),
                stroke: i === 0 ? 'rgba(185,166,255,0.22)' : 'rgba(185,166,255,0.12)',
                'stroke-width': '1'
            }));
            const leftLbl = svgEl('text', {
                x: pad.left - 8, y: (y + 4).toFixed(1),
                'text-anchor': 'end', fill: '#8f98c8', 'font-size': '12'
            });
            leftLbl.textContent = formatTokenCount(yMax * frac);
            svg.appendChild(leftLbl);
        }

        const slotW = plotW / points.length;
        const rangeKey = data?.range || insightsRange;
        const stepSeconds = Number(data?.step_seconds) || 60;
        const labelStep = rangeKey === '1h' ? 10 : 4;

        if (isCum) {
            const yFor = val => baseBottom - (val / yMax) * plotH;
            const buildStepPts = arr => {
                const pts = [`${pad.left.toFixed(1)},${baseBottom.toFixed(1)}`];
                for (let i = 0; i < arr.length; i++) {
                    const xL = pad.left + i * slotW;
                    const xR = pad.left + (i + 1) * slotW;
                    const y = yFor(arr[i]);
                    pts.push(`${xL.toFixed(1)},${y.toFixed(1)}`);
                    pts.push(`${xR.toFixed(1)},${y.toFixed(1)}`);
                }
                return pts;
            };

            const realPts = buildStepPts(cum);
            const areaPts = [
                `${pad.left.toFixed(1)},${baseBottom.toFixed(1)}`,
                ...realPts.slice(1),
                `${(W - pad.right).toFixed(1)},${baseBottom.toFixed(1)}`
            ];
            svg.appendChild(svgEl('polygon', {
                points: areaPts.join(' '),
                fill: 'url(#gradCumArea)'
            }));
            svg.appendChild(svgEl('polyline', {
                points: realPts.join(' '),
                fill: 'none', stroke: '#c9b8ff', 'stroke-width': '2'
            }));

            for (let i = 0; i < points.length; i++) {
                const realSaved = (Number(points[i].proxy_saved) || 0) + (Number(points[i].compile_saved) || 0);
                if (realSaved > 0) {
                    const cx = pad.left + (i + 0.5) * slotW;
                    svg.appendChild(svgEl('circle', {
                        cx: cx.toFixed(1), cy: yFor(cum[i]).toFixed(1), r: '3.5',
                        fill: '#eef0ff'
                    }));
                }
            }

            const finalCum = cum[cum.length - 1] || 0;
            const finalY = yFor(finalCum);
            const endLbl = svgEl('text', {
                x: (W - pad.right).toFixed(1),
                y: Math.max(pad.top + 12, finalY - 8).toFixed(1),
                'text-anchor': 'end', fill: '#eef0ff', 'font-size': '13', 'font-weight': '600'
            });
            endLbl.textContent = `累计 ${formatTokenCount(finalCum)}`;
            svg.appendChild(endLbl);

            if (hasDryRun) {
                const dryPts = buildStepPts(dcum);
                svg.appendChild(svgEl('polyline', {
                    points: dryPts.join(' '),
                    fill: 'none', stroke: '#e9c98b', 'stroke-width': '1.6',
                    'stroke-dasharray': '5 4'
                }));
                const finalDry = dcum[dcum.length - 1] || 0;
                const finalDryY = yFor(finalDry);
                const collide = Math.abs(finalDryY - finalY) < 16;
                const dryLblY = collide
                    ? Math.min(baseBottom - 4, finalDryY + 16)
                    : Math.max(pad.top + 12, finalDryY - 8);
                const dryLbl = svgEl('text', {
                    x: (W - pad.right).toFixed(1),
                    y: dryLblY.toFixed(1),
                    'text-anchor': 'end', fill: '#e9c98b', 'font-size': '13', 'font-weight': '600'
                });
                dryLbl.textContent = `潜在 ${formatTokenCount(finalDry)}`;
                svg.appendChild(dryLbl);
            }
        } else {
            const realW = hasDryRun ? Math.max(2, slotW * 0.42) : Math.max(2, slotW * 0.62);
            const dryW = Math.max(2, slotW * 0.42);
            points.forEach((pt, idx) => {
                const cx = pad.left + (idx + 0.5) * slotW;
                const bx = hasDryRun ? cx - slotW * 0.44 : cx - realW / 2;
                const pSaved = Number(pt.proxy_saved) || 0;
                const cSaved = Number(pt.compile_saved) || 0;
                const drSaved = Number(pt.dry_run_saved) || 0;

                const pH = (pSaved / yMax) * plotH;
                const cH = (cSaved / yMax) * plotH;
                if (pH > 0) {
                    svg.appendChild(svgEl('rect', {
                        x: bx.toFixed(1), y: (baseBottom - pH).toFixed(1),
                        width: realW.toFixed(1), height: pH.toFixed(1),
                        rx: '3', fill: 'url(#gradProxy)'
                    }));
                }
                if (cH > 0) {
                    svg.appendChild(svgEl('rect', {
                        x: bx.toFixed(1), y: (baseBottom - pH - cH).toFixed(1),
                        width: realW.toFixed(1), height: cH.toFixed(1),
                        rx: '3', fill: 'url(#gradCompile)'
                    }));
                }
                if (hasDryRun && drSaved > 0) {
                    const drH = (drSaved / yMax) * plotH;
                    svg.appendChild(svgEl('rect', {
                        x: (cx + slotW * 0.02).toFixed(1),
                        y: (baseBottom - drH).toFixed(1),
                        width: dryW.toFixed(1),
                        height: drH.toFixed(1),
                        rx: '3',
                        fill: 'rgba(233,201,139,0.08)',
                        stroke: '#e9c98b',
                        'stroke-width': '1.2',
                        'stroke-dasharray': '4 3'
                    }));
                }
                const realTotal = pSaved + cSaved;
                if (nonZeroCount <= 12 && realTotal > 0) {
                    const valLbl = svgEl('text', {
                        x: (bx + realW / 2).toFixed(1),
                        y: Math.max(pad.top + 10, baseBottom - pH - cH - 5).toFixed(1),
                        'text-anchor': 'middle', fill: '#eef0ff', 'font-size': '11'
                    });
                    valLbl.textContent = formatTokenCount(realTotal);
                    svg.appendChild(valLbl);
                }
            });
        }

        // X 轴时间刻度
        points.forEach((pt, idx) => {
            if (idx % labelStep === 0 || idx === points.length - 1) {
                if (idx === points.length - 1 && (idx % labelStep) < Math.ceil(labelStep / 2) && idx !== 0) {
                    // 避免最后一个刻度与倒数第二个过近重叠
                } else {
                    const cx = pad.left + (idx + 0.5) * slotW;
                    const xLbl = svgEl('text', {
                        x: cx.toFixed(1), y: H - 12,
                        'text-anchor': 'middle', fill: '#8f98c8', 'font-size': '12'
                    });
                    xLbl.textContent = formatInsightsPointTime(pt.t, rangeKey, false);
                    svg.appendChild(xLbl);
                }
            }
        });

        // 悬停标线与 HTML 提示卡
        const guideLine = svgEl('line', {
            x1: 0, y1: pad.top, x2: 0, y2: baseBottom,
            stroke: 'rgba(238,240,255,0.35)', 'stroke-dasharray': '3 3', visibility: 'hidden'
        });
        svg.appendChild(guideLine);

        const tip = document.createElement('div');
        tip.className = 'chart-tooltip hidden';

        const showInsightsTooltip = idx => {
            const pt = points[idx];
            if (!pt) return;
            const cx = pad.left + (idx + 0.5) * slotW;
            guideLine.setAttribute('x1', cx.toFixed(1));
            guideLine.setAttribute('x2', cx.toFixed(1));
            guideLine.setAttribute('visibility', 'visible');

            const lines = describeInsightsPoint(pt, cum[idx] || 0, rangeKey, stepSeconds);
            tip.replaceChildren();
            lines.forEach((line, lineIdx) => {
                const row = document.createElement('div');
                if (lineIdx === 0) row.className = 'chart-tooltip-title';
                row.textContent = line;
                tip.appendChild(row);
            });
            tip.style.left = `${((cx / W) * 100).toFixed(2)}%`;
            if (idx < points.length * 0.25) tip.style.transform = 'translateX(0)';
            else if (idx > points.length * 0.75) tip.style.transform = 'translateX(-100%)';
            else tip.style.transform = 'translateX(-50%)';
            tip.classList.remove('hidden');
        };

        points.forEach((_pt, idx) => {
            const slotX = pad.left + idx * slotW;
            const hit = svgEl('rect', {
                x: slotX.toFixed(1), y: pad.top, width: slotW.toFixed(1), height: plotH,
                fill: 'transparent'
            });
            hit.onmouseenter = () => showInsightsTooltip(idx);
            svg.appendChild(hit);
        });

        svg.onmouseleave = () => {
            tip.classList.add('hidden');
            guideLine.setAttribute('visibility', 'hidden');
        };

        container.appendChild(svg);
        container.appendChild(tip);
    }

    async function loadSavingsInsights(range) {
        if (range) insightsRange = range;
        syncInsightsRangeButtons();
        const reqSeq = ++insightsRequestSeq;
        const emptyEl = document.getElementById('insightsEmpty');
        const chartEl = document.getElementById('insightsChart');
        try {
            const res = await fetch(`/api/savings?range=${encodeURIComponent(insightsRange)}`);
            const raw = await res.text();
            if (reqSeq !== insightsRequestSeq) return;
            const data = raw ? JSON.parse(raw) : {};
            if (!res.ok) {
                throw new Error(data.detail || `HTTP ${res.status}`);
            }
            renderSavingsKpis(data);
            renderSavingsChart(data);
        } catch (err) {
            if (reqSeq !== insightsRequestSeq) return;
            if (chartEl) chartEl.replaceChildren();
            if (emptyEl) {
                emptyEl.textContent = `加载节省趋势失败：${err.message || '请求错误'}`;
                emptyEl.classList.remove('hidden');
            }
        }
    }

    function ensureInsightsAutoRefresh() {
        if (insightsRefreshTimer !== null || typeof setInterval !== 'function') return;
        insightsRefreshTimer = setInterval(() => {
            const view = document.getElementById('viewInsights');
            if (view && !view.classList.contains('hidden')) {
                loadSavingsInsights();
            }
        }, 30000);
    }
