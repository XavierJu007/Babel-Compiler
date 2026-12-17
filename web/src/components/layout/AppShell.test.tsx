import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { useState } from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AUTH_TOKEN_STORAGE_KEY, clearBabelAuthToken, fetchJSON } from '../../api/client';
import App from '../../App';
import { LOW_POWER_STORAGE_KEY } from '../../runtime/LowPowerContext';
import { ToastProvider } from '../ui/ToastProvider';
import AppShell, { SIDEBAR_COLLAPSED_KEY, type WorkspaceTabId } from './AppShell';

const MOCK_HEALTHZ = {
  status: 'ok',
  version: 'v2.0.0',
  compiler_status: 'ready',
  policy_mode: 'active',
  strategy_preset: 'balanced',
  circuit: { state: 'CLOSED' },
  concurrency: { limit: 4, in_flight: 0 },
  adaptive_concurrency: {},
  proxy_speed: { dry_run: false },
  metrics: { requests_total: 12, adopted_saved_tokens_total: 4200 },
  roi: {},
  breakdown: { by_role: {}, by_protocol: {} },
  profile: { name: 'main', token_encoding: 'o200k_base' },
  cache: { entries: 3, bytes: 1024 },
};

describe('AppShell & Design Guardrails', () => {
  beforeEach(() => {
    localStorage.clear();
    clearBabelAuthToken();
    document.documentElement.removeAttribute('data-theme');
    document.documentElement.removeAttribute('data-low-power');
    vi.restoreAllMocks();
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        return new Response(JSON.stringify(MOCK_HEALTHZ), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
    });
  });

  it('defaults to night theme, switches themes, and toggles Low-Power Mode', async () => {
    render(<App />);

    await waitFor(() => {
      expect(document.documentElement.getAttribute('data-theme')).toBe('night');
    });

    fireEvent.click(screen.getByRole('button', { name: 'Dark' }));
    expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
    expect(localStorage.getItem('babel_theme')).toBe('dark');

    fireEvent.click(screen.getByRole('button', { name: 'Light' }));
    expect(document.documentElement.getAttribute('data-theme')).toBe('light');
    expect(localStorage.getItem('babel_theme')).toBe('light');

    // Low-Power Mode toggle persists and marks documentElement
    const lowPowerBtn = screen.getByRole('button', { name: '切换低功耗模式' });
    expect(lowPowerBtn).toHaveAttribute('aria-pressed', 'false');
    fireEvent.click(lowPowerBtn);
    expect(lowPowerBtn).toHaveAttribute('aria-pressed', 'true');
    expect(document.documentElement.getAttribute('data-low-power')).toBe('true');
    expect(localStorage.getItem(LOW_POWER_STORAGE_KEY)).toBe('1');
  });

  it('persists collapsible left rail state and supports vertical keyboard navigation', async () => {
    render(<App />);

    const aside = screen.getByLabelText('工作区侧边栏');
    expect(aside).toHaveAttribute('data-sidebar-collapsed', 'false');

    fireEvent.click(screen.getByRole('button', { name: '收起侧边栏' }));
    expect(aside).toHaveAttribute('data-sidebar-collapsed', 'true');
    expect(localStorage.getItem(SIDEBAR_COLLAPSED_KEY)).toBe('1');

    fireEvent.keyDown(window, { key: '[' });
    expect(aside).toHaveAttribute('data-sidebar-collapsed', 'false');
    expect(localStorage.getItem(SIDEBAR_COLLAPSED_KEY)).toBe('0');

    const proxyTab = screen.getByRole('tab', { name: '透明代理' });
    proxyTab.focus();
    fireEvent.keyDown(proxyTab, { key: 'ArrowDown' });
    await waitFor(() => {
      expect(screen.getByRole('tab', { name: '节省看板' })).toHaveAttribute('aria-selected', 'true');
    });
  });

  it('opens and closes the mobile navigation drawer', async () => {
    render(<App />);

    fireEvent.click(screen.getByRole('button', { name: '打开导航菜单' }));
    const drawer = await screen.findByRole('dialog', { name: '移动端工作区导航' });
    expect(drawer.parentElement?.parentElement).toBe(document.body);

    fireEvent.click(within(drawer).getByRole('tab', { name: '领域库' }));
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '移动端工作区导航' })).not.toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: '打开导航菜单' }));
    await screen.findByRole('dialog', { name: '移动端工作区导航' });
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '移动端工作区导航' })).not.toBeInTheDocument();
    });
  });

  it('opens inline AuthBanner on 401 and unlocks sessionStorage BABEL_AUTH_TOKEN', async () => {
    render(<App />);

    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ detail: '需要鉴权凭据' }), {
        status: 401,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    await act(async () => {
      await expect(fetchJSON('/api/config')).rejects.toThrow('需要鉴权凭据');
    });

    const input = await screen.findByLabelText('BABEL_AUTH_TOKEN');
    fireEvent.change(input, { target: { value: 'my-session-secret' } });
    fireEvent.click(screen.getByRole('button', { name: '解锁会话' }));

    await waitFor(() => {
      expect(sessionStorage.getItem(AUTH_TOKEN_STORAGE_KEY)).toBe('my-session-secret');
      expect(screen.queryByLabelText('BABEL_AUTH_TOKEN')).not.toBeInTheDocument();
    });
  });

  it('opens CommandPalette with Cmd/Ctrl+K, closes immediately on Escape, and switches workspaces', async () => {
    render(<App />);

    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    const dialog = await screen.findByRole('dialog', { name: '命令面板' });
    expect(dialog).toBeInTheDocument();

    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '命令面板' })).not.toBeInTheDocument();
    });

    fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
    await screen.findByRole('dialog', { name: '命令面板' });

    fireEvent.click(screen.getByRole('option', { name: /前往 提示词编译/ }));
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: '提示词编译台' })).toBeInTheDocument();
    });
  });

  it('toggles ShortcutsModal via ?, AppShell button, and CommandPalette while ignoring editable inputs', async () => {
    render(<App />);

    const inputEl = document.createElement('input');
    document.body.appendChild(inputEl);
    inputEl.focus();
    fireEvent.keyDown(inputEl, { key: '?' });
    expect(screen.queryByRole('dialog', { name: '快捷键参考' })).not.toBeInTheDocument();
    inputEl.remove();

    fireEvent.keyDown(window, { key: '?' });
    const shortcutsDialog = await screen.findByRole('dialog', { name: '快捷键参考' });
    expect(shortcutsDialog.parentElement?.parentElement).toBe(document.body);

    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '快捷键参考' })).not.toBeInTheDocument();
    });

    fireEvent.click(screen.getByRole('button', { name: '快捷键参考' }));
    await screen.findByRole('dialog', { name: '快捷键参考' });
    fireEvent.click(screen.getByRole('button', { name: '完成' }));
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '快捷键参考' })).not.toBeInTheDocument();
    });

    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    await screen.findByRole('dialog', { name: '命令面板' });
    fireEvent.click(screen.getByRole('option', { name: /查看键盘快捷键指南/ }));
    await screen.findByRole('dialog', { name: '快捷键参考' });
  });

  it('enforces zero-pill architectural geometry, light ok contrast, zero radial halos, strict CSP, and non-preloaded 3D config', () => {
    const html = readFileSync(resolve(process.cwd(), 'index.html'), 'utf-8');
    const viteCfg = readFileSync(resolve(process.cwd(), 'vite.config.ts'), 'utf-8');
    const tokensCss = readFileSync(resolve(process.cwd(), 'src/styles/tokens.css'), 'utf-8');
    const globalsCss = readFileSync(resolve(process.cwd(), 'src/styles/globals.css'), 'utf-8');
    const statusTag = readFileSync(resolve(process.cwd(), 'src/components/ui/StatusTag.tsx'), 'utf-8');
    const spotlightCard = readFileSync(resolve(process.cwd(), 'src/components/react-bits/SpotlightCard.tsx'), 'utf-8');
    const confirmDialog = readFileSync(resolve(process.cwd(), 'src/components/ui/ConfirmDialog.tsx'), 'utf-8');
    const toastProvider = readFileSync(resolve(process.cwd(), 'src/components/ui/ToastProvider.tsx'), 'utf-8');
    const shortcutsModal = readFileSync(resolve(process.cwd(), 'src/components/layout/ShortcutsModal.tsx'), 'utf-8');

    expect(html).not.toMatch(/https?:\/\//i);
    expect(tokensCss).not.toMatch(/https?:\/\//i);
    expect(globalsCss).not.toMatch(/https?:\/\//i);
    expect(tokensCss).not.toMatch(/9999px/);
    expect(tokensCss).toContain('--status-ok: #0f6b3d');
    expect(tokensCss).toContain('--status-degraded: #9a3412');
    expect(viteCfg).toContain('modulePreload');
    expect(viteCfg).toContain('resolveDependencies');
    expect(spotlightCard).not.toMatch(/radial-gradient/);
    expect(statusTag).not.toMatch(/rounded-full/);
    expect(confirmDialog).not.toMatch(/rounded-full|window\.confirm/);
    expect(toastProvider).not.toMatch(/rounded-full/);
    expect(shortcutsModal).not.toMatch(/rounded-full/);
  });

  it('portals overlays above sticky chrome, keeps main free of z-10 trap, and omits background decorative 3D canvas', async () => {
    const { container } = render(<App />);

    const mainEl = container.querySelector('main');
    expect(mainEl).not.toBeNull();
    expect(mainEl?.className).not.toContain('z-10');

    // No decorative background 3D lattice canvas running inside AppShell
    expect(container.querySelector('[data-lattice-mode="r3f-webgl"]')).toBeNull();
    expect(container.querySelector('canvas')).toBeNull();

    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    const dialog = await screen.findByRole('dialog', { name: '命令面板' });
    expect(dialog.parentElement?.parentElement).toBe(document.body);
  });

  it('catches view render crashes in WorkspaceErrorBoundary and recovers via retry or return to proxy', async () => {
    const consoleErrSpy = vi.spyOn(console, 'error').mockImplementation(() => {});
    let shouldThrow = true;

    function CrashableView({ tab }: { tab: WorkspaceTabId }) {
      if (tab === 'insights' && shouldThrow) {
        throw new Error('chart boom');
      }
      return <div>normal-view-{tab}</div>;
    }

    function Harness() {
      const [tab, setTab] = useState<WorkspaceTabId>('insights');
      return (
        <AppShell activeTab={tab} onTabChange={setTab}>
          {() => <CrashableView tab={tab} />}
        </AppShell>
      );
    }

    render(<Harness />);

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('视图渲染异常');
    expect(alert).toHaveTextContent('chart boom');

    shouldThrow = false;
    fireEvent.click(screen.getByRole('button', { name: '重试当前视图' }));
    expect(await screen.findByText('normal-view-insights')).toBeInTheDocument();

    shouldThrow = true;
    fireEvent.click(screen.getByRole('tab', { name: '透明代理' }));
    expect(await screen.findByText('normal-view-proxy')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('tab', { name: '节省看板' }));
    expect(await screen.findByText('视图渲染异常')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '返回透明代理' }));
    expect(await screen.findByText('normal-view-proxy')).toBeInTheDocument();
    consoleErrSpy.mockRestore();
  });

  it('syncs theme and auth state bidirectionally between SettingsView and AppShell', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        return new Response(JSON.stringify(MOCK_HEALTHZ), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.includes('/api/config')) {
        return new Response(
          JSON.stringify({
            active_profile: 'main',
            profiles: { main: { name: 'main', has_api_key: true } },
            token_encodings: ['estimate'],
            validation_modes: ['compare'],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
    });

    render(<App initialTab="settings" />);

    const lightSettingsBtn = await screen.findByRole('button', { name: '浅色 light' });
    fireEvent.click(lightSettingsBtn);

    const sidebarLightBtn = screen.getByRole('button', { name: 'Light' });
    expect(sidebarLightBtn).toHaveAttribute('aria-pressed', 'true');
    expect(document.documentElement.getAttribute('data-theme')).toBe('light');
    const logos = screen.getAllByAltText('Babel Compiler');
    expect(logos.some((img) => img.getAttribute('src') === '/assets/babel-logo-light.png')).toBe(true);

    fireEvent.click(screen.getByRole('button', { name: 'Dark' }));
    expect(screen.getByRole('button', { name: '暗黑 dark' })).toHaveAttribute('aria-pressed', 'true');
    expect(logos.some((img) => img.getAttribute('src') === '/assets/babel-logo-dark.png')).toBe(true);

    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      new Response(JSON.stringify({ detail: '需要令牌' }), {
        status: 401,
        headers: { 'Content-Type': 'application/json' },
      }),
    );
    await act(async () => {
      await expect(fetchJSON('/api/config')).rejects.toThrow('需要令牌');
    });
    expect(await screen.findByLabelText('BABEL_AUTH_TOKEN')).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText('会话 BABEL_AUTH_TOKEN'), { target: { value: 'settings-secret' } });
    fireEvent.click(screen.getByRole('button', { name: '应用凭据' }));
    await waitFor(() => {
      expect(screen.queryByLabelText('BABEL_AUTH_TOKEN')).not.toBeInTheDocument();
      expect(sessionStorage.getItem(AUTH_TOKEN_STORAGE_KEY)).toBe('settings-secret');
    });
  });

  it('skips background refreshHealth ticks when document.hidden is true and aborts on unmount', async () => {
    vi.useFakeTimers();
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(JSON.stringify(MOCK_HEALTHZ), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    const { unmount } = render(
      <ToastProvider>
        <AppShell activeTab="proxy" onTabChange={vi.fn()}>
          {() => <div>body</div>}
        </AppShell>
      </ToastProvider>,
    );

    expect(fetchSpy).toHaveBeenCalledTimes(1);
    const firstSignal = fetchSpy.mock.calls[0]?.[1]?.signal as AbortSignal;
    expect(firstSignal).toBeDefined();

    Object.defineProperty(document, 'hidden', { configurable: true, value: true });
    await act(async () => {
      vi.advanceTimersByTime(15000);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(1);

    Object.defineProperty(document, 'hidden', { configurable: true, value: false });
    await act(async () => {
      vi.advanceTimersByTime(15000);
    });
    expect(fetchSpy).toHaveBeenCalledTimes(2);
    const secondSignal = fetchSpy.mock.calls[1]?.[1]?.signal as AbortSignal;

    unmount();
    expect(secondSignal.aborted).toBe(true);
    vi.useRealTimers();
  });

  it('refreshes AppShell rail and footer health immediately on Settings save, Proxy reset, and babel:health-refresh', async () => {
    let currentProfile = 'main';
    let currentCircuit = 'OPEN';

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        return new Response(
          JSON.stringify({
            ...MOCK_HEALTHZ,
            circuit: { state: currentCircuit, failures: currentCircuit === 'OPEN' ? 3 : 0, threshold: 3 },
            profile: { ...MOCK_HEALTHZ.profile, name: currentProfile },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.includes('/api/config') && (!init?.method || init.method === 'GET')) {
        return new Response(
          JSON.stringify({
            active_profile: currentProfile,
            profiles: {
              main: { name: 'main', has_api_key: true },
              backup: { name: 'backup', has_api_key: true },
            },
            token_encodings: ['estimate'],
            validation_modes: ['compare'],
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.includes('/api/config') && init?.method === 'POST') {
        const body = JSON.parse(String(init.body || '{}')) as { action?: string; profile_name?: string };
        if (body.action === 'save' && body.profile_name) {
          currentProfile = body.profile_name;
        }
        return new Response(JSON.stringify({ status: 'ok' }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.includes('/api/logs') && init?.method === 'POST') {
        const body = JSON.parse(String(init.body || '{}')) as { action?: string };
        if (body.action === 'reset_circuit') {
          currentCircuit = 'CLOSED';
        }
        return new Response(
          JSON.stringify({
            status: 'ok',
            redact_enabled: true,
            circuit: { state: currentCircuit },
            proxy_speed: { dry_run: false },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      if (url.includes('/api/logs')) {
        return new Response(
          JSON.stringify({
            redact_enabled: true,
            circuit: { state: currentCircuit },
            concurrency: { limit: 4, in_flight: 0 },
            adaptive_concurrency: {},
            proxy_speed: { dry_run: false },
            metrics: MOCK_HEALTHZ.metrics,
            roi: {},
            breakdown: { by_role: {}, by_protocol: {} },
            storage: { entries: 0, max_entries: 500, unique_bytes: 0, logical_bytes: 0, dedup_saved_bytes: 0, max_bytes: 1024, evicted_bodies: 0 },
            setup: {},
            logs: [],
            pagination: { page: 1, page_size: 20, total_logs: 0, filtered_total: 0, total_pages: 1 },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
    });

    render(<App initialTab="settings" />);

    expect((await screen.findAllByText('方案 main')).length).toBeGreaterThanOrEqual(2);
    expect(screen.getAllByText('熔断 OPEN').length).toBeGreaterThanOrEqual(2);

    // Expand 高级设置 to switch to backup profile and save
    fireEvent.click(await screen.findByRole('button', { name: /高级设置/ }));
    fireEvent.change(await screen.findByLabelText('选择已有方案'), { target: { value: 'backup' } });
    fireEvent.click(screen.getByRole('button', { name: '保存并激活方案' }));

    await waitFor(() => {
      expect(screen.getAllByText('方案 backup').length).toBeGreaterThanOrEqual(2);
    });

    // Switch to ProxyView and reset circuit -> AppShell rail & footer immediately show 熔断 CLOSED
    fireEvent.click(screen.getByRole('tab', { name: '透明代理' }));
    fireEvent.click(await screen.findByRole('button', { name: /立即恢复编译/ }));

    await waitFor(() => {
      expect(screen.getAllByText('熔断 CLOSED').length).toBeGreaterThanOrEqual(2);
    });

    currentProfile = 'external';
    await act(async () => {
      window.dispatchEvent(new CustomEvent('babel:health-refresh'));
    });

    await waitFor(() => {
      expect(screen.getAllByText('方案 external').length).toBeGreaterThanOrEqual(2);
    });
  });

  it('surfaces quiet read-only update hint in footer & AboutPosterModal with modernized v2.3.0 CLI commands (UI-8, UI-9)', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/healthz')) {
        return new Response(
          JSON.stringify({
            ...MOCK_HEALTHZ,
            version: 'v2.3.0',
            circuit: { state: 'CLOSED', remaining_sec: 0 },
            concurrency: { limit: 4, in_flight: 0, fg_waiting: 0 },
            adaptive_concurrency: { limit: 4, rate_limit_total: 0, waiters: 0 },
            update_check: {
              latest_version: 'v2.4.0',
              update_available: true,
              checked_at: '2026-12-17T08:00:00Z',
            },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        );
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } });
    });

    render(<App />);

    const footerHint = await screen.findByTestId('footer-update-hint');
    expect(footerHint).toHaveTextContent('可升级 v2.4.0');

    fireEvent.click(footerHint);
    const aboutDialog = await screen.findByRole('dialog', { name: '关于 Babel Compiler' });
    expect(within(aboutDialog).getByTestId('about-update-hint')).toHaveTextContent('检测到新版本 v2.4.0');
    expect(within(aboutDialog).getByTestId('about-update-hint')).toHaveTextContent('babel upgrade');
    expect(aboutDialog).toHaveTextContent('babel install');
    expect(aboutDialog).toHaveTextContent('babel wrap -- claude');
    expect(aboutDialog).toHaveTextContent('babel doctor --json');
    expect(aboutDialog).not.toHaveTextContent('babel doctor -json');
  });
});
