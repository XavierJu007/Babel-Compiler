import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AUTH_TOKEN_STORAGE_KEY, clearBabelAuthToken, fetchJSON } from '../../api/client';
import App from '../../App';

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

  it('opens CommandPalette with Cmd/Ctrl+K and switches workspaces', async () => {
    render(<App />);

    fireEvent.keyDown(window, { key: 'k', metaKey: true });
    const dialog = await screen.findByRole('dialog', { name: '命令面板' });
    expect(dialog).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: /前往 提示词编译/ }));
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: /提示词编译台/ })).toBeInTheDocument();
    });
  });

  it('enforces zero-pill architectural geometry and strict CSP (zero external CDNs)', () => {
    const html = readFileSync(resolve(process.cwd(), 'index.html'), 'utf-8');
    const tokensCss = readFileSync(resolve(process.cwd(), 'src/styles/tokens.css'), 'utf-8');
    const globalsCss = readFileSync(resolve(process.cwd(), 'src/styles/globals.css'), 'utf-8');
    const statusTag = readFileSync(resolve(process.cwd(), 'src/components/ui/StatusTag.tsx'), 'utf-8');

    expect(html).not.toMatch(/https?:\/\//i);
    expect(tokensCss).not.toMatch(/https?:\/\//i);
    expect(globalsCss).not.toMatch(/https?:\/\//i);
    expect(tokensCss).not.toMatch(/9999px/);
    expect(statusTag).not.toMatch(/rounded-full/);
  });

  it('portals overlays above sticky header and removes stacking/pointer traps on main and canvas', async () => {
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
