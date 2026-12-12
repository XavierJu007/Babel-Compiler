import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AUTH_TOKEN_STORAGE_KEY, clearBabelAuthToken, fetchJSON } from '../../api/client';
import App from '../../App';
import { SIDEBAR_COLLAPSED_KEY } from './AppShell';

const MOCK_HEALTHZ = {
  status: 'ok',
  version: 'v0.99.0',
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

  it('defaults to night theme and switches between night, dark, and light themes', async () => {
    render(<App />);

    await waitFor(() => {
      expect(document.documentElement.getAttribute('data-theme')).toBe('night');
    });

    const darkBtn = screen.getByRole('button', { name: 'Dark' });
    fireEvent.click(darkBtn);
    expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
    expect(localStorage.getItem('babel_theme')).toBe('dark');

    const lightBtn = screen.getByRole('button', { name: 'Light' });
    fireEvent.click(lightBtn);
    expect(document.documentElement.getAttribute('data-theme')).toBe('light');
    expect(localStorage.getItem('babel_theme')).toBe('light');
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

  it('opens CommandPalette with Cmd/Ctrl+K, closes immediately on Escape before focus settles, and switches workspaces', async () => {
    render(<App />);

    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    const dialog = await screen.findByRole('dialog', { name: '命令面板' });
    expect(dialog).toBeInTheDocument();

    // Immediate Escape on window (before setTimeout focus moves into input) must close CommandPalette
    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '命令面板' })).not.toBeInTheDocument();
    });

    fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
    await screen.findByRole('dialog', { name: '命令面板' });

    fireEvent.click(screen.getByRole('button', { name: /前往 提示词编译/ }));
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: /提示词编译台/ })).toBeInTheDocument();
    });
  });

  it('toggles ShortcutsModal via ?, AppShell button, and CommandPalette while ignoring editable inputs', async () => {
    render(<App />);

    // Typing ? inside an input must NOT open ShortcutsModal
    const inputEl = document.createElement('input');
    document.body.appendChild(inputEl);
    inputEl.focus();
    fireEvent.keyDown(inputEl, { key: '?' });
    expect(screen.queryByRole('dialog', { name: '快捷键参考' })).not.toBeInTheDocument();
    inputEl.remove();

    // Global ? opens ShortcutsModal portaled to body
    fireEvent.keyDown(window, { key: '?' });
    const shortcutsDialog = await screen.findByRole('dialog', { name: '快捷键参考' });
    expect(shortcutsDialog.parentElement?.parentElement).toBe(document.body);

    fireEvent.keyDown(window, { key: 'Escape' });
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '快捷键参考' })).not.toBeInTheDocument();
    });

    // Trigger via rail button
    fireEvent.click(screen.getByRole('button', { name: '快捷键参考' }));
    await screen.findByRole('dialog', { name: '快捷键参考' });
    fireEvent.click(screen.getByRole('button', { name: '完成' }));
    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: '快捷键参考' })).not.toBeInTheDocument();
    });

    // Trigger via CommandPalette
    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    await screen.findByRole('dialog', { name: '命令面板' });
    fireEvent.click(screen.getByRole('button', { name: /查看键盘快捷键指南/ }));
    await screen.findByRole('dialog', { name: '快捷键参考' });
  });

  it('enforces zero-pill architectural geometry, light ok contrast, zero radial halos, and strict CSP', () => {
    const html = readFileSync(resolve(process.cwd(), 'index.html'), 'utf-8');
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
    expect(spotlightCard).not.toMatch(/radial-gradient/);
    expect(statusTag).not.toMatch(/rounded-full/);
    expect(confirmDialog).not.toMatch(/rounded-full|window\.confirm/);
    expect(toastProvider).not.toMatch(/rounded-full/);
    expect(shortcutsModal).not.toMatch(/rounded-full/);
  });

  it('portals overlays above sticky chrome and removes stacking/pointer traps on main and canvas', async () => {
    const { container } = render(<App />);

    const mainEl = container.querySelector('main');
    expect(mainEl).not.toBeNull();
    expect(mainEl?.className).not.toContain('z-10');

    const canvasBackdrop = container.querySelector('[aria-hidden="true"].fixed');
    expect(canvasBackdrop?.className).toContain('pointer-events-none');

    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    const dialog = await screen.findByRole('dialog', { name: '命令面板' });
    expect(dialog.parentElement?.parentElement).toBe(document.body);
  });
});
