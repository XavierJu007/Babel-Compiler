    // ==================== 0. 应用外壳：主题与底部状态栏 ====================
    const THEME_STORAGE_KEY = 'babel_theme';
    const DEFAULT_THEME = 'night';
    const THEME_PREFERENCES = ['night', 'dark', 'light', 'system'];
    let themeMediaQuery = null;

    function getThemePreference() {
        let pref = DEFAULT_THEME;
        try {
            pref = localStorage.getItem(THEME_STORAGE_KEY) || DEFAULT_THEME;
        } catch (e) {}
        return THEME_PREFERENCES.includes(pref) ? pref : DEFAULT_THEME;
    }

    function resolveTheme(pref) {
        if (pref === 'system') {
            return themeMediaQuery && themeMediaQuery.matches ? 'light' : DEFAULT_THEME;
        }
        return pref;
    }

    function syncThemeControls(pref) {
        for (const key of THEME_PREFERENCES) {
            const btn = document.getElementById(`themeOpt-${key}`);
            if (!btn) continue;
            const active = key === pref;
            btn.classList.toggle('active', active);
            btn.setAttribute('aria-pressed', String(active));
        }
    }

    function applyTheme(pref) {
        document.documentElement.setAttribute('data-theme', resolveTheme(pref));
        syncThemeControls(pref);
    }

    function setTheme(pref) {
        if (!THEME_PREFERENCES.includes(pref)) return;
        try {
            localStorage.setItem(THEME_STORAGE_KEY, pref);
        } catch (e) {}
        applyTheme(pref);
    }

    function initTheme() {
        themeMediaQuery = window.matchMedia('(prefers-color-scheme: light)');
        themeMediaQuery.addEventListener('change', () => {
            if (getThemePreference() === 'system') applyTheme('system');
        });
        applyTheme(getThemePreference());
    }

    function updateStatusBar(fields) {
        const set = (id, text) => {
            const el = document.getElementById(id);
            if (el && text !== undefined) el.textContent = text;
        };
        if (fields.online !== undefined) {
            const dot = document.getElementById('statusDot');
            if (dot) dot.className = `status-dot ${fields.online ? 'is-ok' : 'is-error'}`;
            set('statusService', fields.online ? '服务运行中' : '服务未响应');
        }
        if (fields.profile !== undefined) set('statusProfile', `方案 ${fields.profile || '—'}`);
        if (fields.requests !== undefined) set('statusRequests', `代理请求 ${fields.requests}`);
        if (fields.circuit !== undefined) {
            set('statusCircuit', `熔断 ${fields.circuit}`);
            const el = document.getElementById('statusCircuit');
            if (el) el.classList.toggle('is-warn', fields.circuit !== 'CLOSED');
        }
        if (fields.version !== undefined) set('statusVersion', fields.version ? `Babel ${fields.version}` : '');
    }

    async function refreshServiceStatus() {
        try {
            const res = await fetch('/healthz');
            if (!res.ok) throw new Error(`HTTP ${res.status}`);
            const data = await res.json();
            updateStatusBar({
                online: true,
                requests: Number(data?.metrics?.requests_total) || 0,
                circuit: data?.circuit?.state || 'CLOSED',
                version: data?.version || ''
            });
            const aboutVersion = document.getElementById('aboutVersion');
            if (aboutVersion && data?.version) aboutVersion.textContent = data.version;
        } catch (e) {
            updateStatusBar({ online: false });
        }
    }
