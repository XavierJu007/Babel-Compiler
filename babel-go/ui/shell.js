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

    // ==================== 0.1 管理接口会话凭据 (BABEL_AUTH_TOKEN) ====================
    const AUTH_TOKEN_STORAGE_KEY = 'babel_auth_token';

    function getBabelAuthToken() {
        try {
            if (typeof sessionStorage !== 'undefined' && sessionStorage && typeof sessionStorage.getItem === 'function') {
                return String(sessionStorage.getItem(AUTH_TOKEN_STORAGE_KEY) || '').trim();
            }
        } catch (e) {}
        return '';
    }

    function syncAuthTokenSettingsUI() {
        const hasToken = Boolean(getBabelAuthToken());
        const statusEl = document.getElementById('cfgAuthTokenStatus');
        if (statusEl) {
            statusEl.textContent = hasToken ? '当前会话：已保存 BABEL_AUTH_TOKEN' : '当前会话：未设置';
        }
        const cfgInput = document.getElementById('cfgAdminAuthToken');
        if (cfgInput) {
            cfgInput.placeholder = hasToken
                ? '当前会话已保存（输入新凭据覆盖，或点击清除）'
                : '输入 BABEL_AUTH_TOKEN（仅当前会话）';
        }
    }

    function setBabelAuthToken(token) {
        const clean = String(token || '').trim();
        try {
            if (typeof sessionStorage !== 'undefined' && sessionStorage) {
                if (clean && typeof sessionStorage.setItem === 'function') {
                    sessionStorage.setItem(AUTH_TOKEN_STORAGE_KEY, clean);
                } else if (!clean && typeof sessionStorage.removeItem === 'function') {
                    sessionStorage.removeItem(AUTH_TOKEN_STORAGE_KEY);
                }
            }
        } catch (e) {}
        syncAuthTokenSettingsUI();
        return clean;
    }

    function clearBabelAuthToken() {
        return setBabelAuthToken('');
    }

    function withBabelAuthHeaders(headers) {
        const token = getBabelAuthToken();
        if (!token) return headers;
        if (typeof Headers === 'function' && headers instanceof Headers) {
            const merged = new Headers(headers);
            if (!merged.has('X-Babel-Auth-Token')) {
                merged.set('X-Babel-Auth-Token', token);
            }
            return merged;
        }
        const existing = headers && (headers['X-Babel-Auth-Token'] || headers['x-babel-auth-token']);
        if (existing) return headers;
        return { ...(headers || {}), 'X-Babel-Auth-Token': token };
    }

    function isAPIAuthFailure(status, data, url = '') {
        if (status !== 401) return false;
        const path = String(url || '');
        if (path && !path.startsWith('/api/') && !path.includes('/api/')) {
            return data?.error === 'auth_required';
        }
        return true;
    }

    function showAuthBanner(detail = '') {
        const banner = document.getElementById('authBanner');
        if (!banner) return;
        const wasHidden = banner.classList.contains('hidden');
        const msgEl = document.getElementById('authBannerMsg');
        const input = document.getElementById('authTokenInput');
        if (msgEl) {
            msgEl.textContent = getBabelAuthToken()
                ? '管理接口鉴权失败（当前会话凭据无效或已过期），请更新 BABEL_AUTH_TOKEN：'
                : '服务已启用 BABEL_AUTH_TOKEN 保护，请输入凭据以继续使用管理面板：';
        }
        banner.classList.remove('hidden');
        if (wasHidden && input && typeof input.focus === 'function') {
            input.focus();
        }
    }

    function dismissAuthBanner() {
        const banner = document.getElementById('authBanner');
        if (banner) banner.classList.add('hidden');
    }

    async function retryAuthenticatedViews() {
        const tasks = [];
        if (typeof loadInitConfig === 'function') tasks.push(loadInitConfig());
        if (typeof loadDomainPacks === 'function') tasks.push(loadDomainPacks());
        const isVisible = id => {
            const el = document.getElementById(id);
            return Boolean(el && !el.classList.contains('hidden'));
        };
        if (isVisible('viewProxy') && typeof loadLogs === 'function') {
            tasks.push(loadLogs());
        }
        if (isVisible('viewInsights') && typeof loadSavingsInsights === 'function') {
            tasks.push(loadSavingsInsights());
        }
        if (isVisible('viewHistory') && typeof loadAuditHistory === 'function') {
            tasks.push(loadAuditHistory());
        }
        if (tasks.length > 0) {
            await Promise.allSettled(tasks);
        }
    }

    async function submitAuthTokenBanner(event) {
        if (event && typeof event.preventDefault === 'function') event.preventDefault();
        const input = document.getElementById('authTokenInput');
        const msgEl = document.getElementById('authBannerMsg');
        const token = String(input?.value || '').trim();
        if (!token) {
            if (msgEl) msgEl.textContent = '请输入有效的 BABEL_AUTH_TOKEN：';
            if (input && typeof input.focus === 'function') input.focus();
            return false;
        }
        setBabelAuthToken(token);
        if (input) input.value = '';
        dismissAuthBanner();
        await retryAuthenticatedViews();
        return true;
    }

    async function applySettingsAuthToken() {
        const input = document.getElementById('cfgAdminAuthToken');
        const statusEl = document.getElementById('cfgAuthTokenStatus');
        const token = String(input?.value || '').trim();
        if (!token) {
            if (statusEl) statusEl.textContent = '请输入 BABEL_AUTH_TOKEN，或点击「清除会话凭据」';
            if (input && typeof input.focus === 'function') input.focus();
            return false;
        }
        setBabelAuthToken(token);
        if (input) input.value = '';
        dismissAuthBanner();
        await retryAuthenticatedViews();
        return true;
    }

    function clearBabelAuthTokenUI() {
        clearBabelAuthToken();
        const bannerInput = document.getElementById('authTokenInput');
        if (bannerInput) bannerInput.value = '';
        const cfgInput = document.getElementById('cfgAdminAuthToken');
        if (cfgInput) cfgInput.value = '';
        const msgEl = document.getElementById('authBannerMsg');
        if (msgEl) msgEl.textContent = '已清除当前会话凭据；如服务端启用了 BABEL_AUTH_TOKEN，请重新输入：';
    }
