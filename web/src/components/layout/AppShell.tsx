import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  Activity,
  BarChart3,
  BookOpen,
  Command,
  History,
  Info,
  Moon,
  Settings,
  Sparkles,
  Sun,
  Terminal,
} from 'lucide-react';
import { apiClient, subscribeAuthRequired } from '../../api/client';
import type { HealthResponse, ResolvedTheme, ThemePreference } from '../../api/types';
import BabelLatticeCanvas from '../three/BabelLatticeCanvas';
import StatusTag from '../ui/StatusTag';
import Tabs, { type TabItem } from '../ui/Tabs';
import AboutPosterModal from './AboutPosterModal';
import AuthBanner from './AuthBanner';
import CommandPalette, { type CommandItem } from './CommandPalette';

export type WorkspaceTabId = 'proxy' | 'insights' | 'history' | 'compiler' | 'domains' | 'settings';

export const THEME_STORAGE_KEY = 'babel_theme';
const THEME_OPTIONS: ThemePreference[] = ['night', 'dark', 'light', 'system'];

function readInitialThemePreference(): ThemePreference {
  try {
    const raw = localStorage.getItem(THEME_STORAGE_KEY);
    if (raw && (THEME_OPTIONS as string[]).includes(raw)) {
      return raw as ThemePreference;
    }
  } catch {
    // Ignore storage read failures in private mode.
  }
  return 'night';
}

function resolveTheme(pref: ThemePreference): ResolvedTheme {
  if (pref === 'system') {
    const prefersLight =
      typeof window !== 'undefined' && window.matchMedia?.('(prefers-color-scheme: light)').matches;
    return prefersLight ? 'light' : 'night';
  }
  return pref;
}

export interface AppShellProps {
  activeTab: WorkspaceTabId;
  onTabChange: (tab: WorkspaceTabId) => void;
  children: (ctx: {
    theme: ResolvedTheme;
    health: HealthResponse | null;
    refreshHealth: () => Promise<void>;
    authRevision: number;
  }) => React.ReactNode;
}

const NAV_TABS: TabItem<WorkspaceTabId>[] = [
  { id: 'proxy', label: '透明代理', icon: <Activity className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'insights', label: '节省看板', icon: <BarChart3 className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'history', label: '历史记录', icon: <History className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'compiler', label: '提示词编译', icon: <Terminal className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'domains', label: '领域库', icon: <BookOpen className="h-3.5 w-3.5" aria-hidden="true" /> },
  { id: 'settings', label: '设置', icon: <Settings className="h-3.5 w-3.5" aria-hidden="true" /> },
];

export default function AppShell({ activeTab, onTabChange, children }: AppShellProps) {
  const [themePref, setThemePref] = useState<ThemePreference>(readInitialThemePreference);
  const [resolvedTheme, setResolvedTheme] = useState<ResolvedTheme>(() => resolveTheme(readInitialThemePreference()));
  const [health, setHealth] = useState<HealthResponse | null>(null);
  const [serviceOnline, setServiceOnline] = useState<boolean | null>(null);
  const [authBannerOpen, setAuthBannerOpen] = useState(false);
  const [authBannerDetail, setAuthBannerDetail] = useState('');
  const [authRevision, setAuthRevision] = useState(0);
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [aboutOpen, setAboutOpen] = useState(false);

  const applyThemePref = useCallback((next: ThemePreference) => {
    setThemePref(next);
    try {
      localStorage.setItem(THEME_STORAGE_KEY, next);
    } catch {
      // Ignore storage write errors.
    }
    const nextResolved = resolveTheme(next);
    setResolvedTheme(nextResolved);
    document.documentElement.setAttribute('data-theme', nextResolved);
  }, []);

  useEffect(() => {
    const resolved = resolveTheme(themePref);
    setResolvedTheme(resolved);
    document.documentElement.setAttribute('data-theme', resolved);

    if (typeof window === 'undefined' || !window.matchMedia) return undefined;
    const mql = window.matchMedia('(prefers-color-scheme: light)');
    const onChange = () => {
      if (themePref === 'system') {
        const nextResolved = resolveTheme('system');
        setResolvedTheme(nextResolved);
        document.documentElement.setAttribute('data-theme', nextResolved);
      }
    };
    mql.addEventListener?.('change', onChange);
    return () => mql.removeEventListener?.('change', onChange);
  }, [themePref]);

  const refreshHealth = useCallback(async () => {
    try {
      const data = await apiClient.healthz();
      setHealth(data);
      setServiceOnline(true);
    } catch {
      setServiceOnline(false);
    }
  }, []);

  useEffect(() => {
    void refreshHealth();
    const timer = window.setInterval(() => {
      void refreshHealth();
    }, 15000);
    return () => window.clearInterval(timer);
  }, [refreshHealth]);

  useEffect(() => {
    return subscribeAuthRequired((payload) => {
      setAuthBannerDetail(payload.detail);
      setAuthBannerOpen(true);
    });
  }, []);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault();
        setPaletteOpen((prev) => !prev);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, []);

  const commandItems = useMemo<CommandItem[]>(
    () => [
      ...NAV_TABS.map((tab) => ({
        id: `nav-${tab.id}`,
        group: '视图',
        label: `前往 ${tab.label}`,
        keywords: tab.id,
        onSelect: () => onTabChange(tab.id),
      })),
      {
        id: 'theme-night',
        group: '主题',
        label: '切换至 Night（星夜靛蓝）',
        keywords: 'theme night',
        onSelect: () => applyThemePref('night'),
      },
      {
        id: 'theme-dark',
        group: '主题',
        label: '切换至 Dark（墨黑极简）',
        keywords: 'theme dark',
        onSelect: () => applyThemePref('dark'),
      },
      {
        id: 'theme-light',
        group: '主题',
        label: '切换至 Light（暖白纸墨）',
        keywords: 'theme light',
        onSelect: () => applyThemePref('light'),
      },
      {
        id: 'open-about',
        group: '系统',
        label: '查看 Babel Compiler 海报与 CLI 速查',
        keywords: 'about poster cli',
        onSelect: () => setAboutOpen(true),
      },
    ],
    [onTabChange, applyThemePref],
  );

  const logoSrc = resolvedTheme === 'light' ? '/assets/babel-logo-light.png' : '/assets/babel-logo-dark.png';
  const circuitState = health?.circuit?.state || 'CLOSED';
  const requestsTotal = Number(health?.metrics?.requests_total ?? 0);
  const savedTotal = Number(health?.metrics?.adopted_saved_tokens_total ?? 0);
  const activeProfileName = health?.profile?.name || '—';

  return (
    <div className="relative flex min-h-screen flex-col bg-[var(--bg-canvas)] text-[var(--text-primary)]">
      {/* Subtle architectural 3D lattice backdrop */}
      <div className="pointer-events-none fixed inset-x-0 top-0 z-0 h-56 opacity-45" aria-hidden="true">
        <BabelLatticeCanvas theme={resolvedTheme} />
      </div>

      <header className="sticky top-0 z-30 border-b border-[var(--border-hairline)] bg-[var(--bg-surface)]/95 backdrop-blur-sm">
        <div className="mx-auto flex h-12 max-w-[1440px] items-center justify-between gap-2 px-3 sm:gap-3 sm:px-4">
          <div className="flex min-w-0 items-center gap-2 sm:gap-3">
            <img src={logoSrc} alt="Babel Compiler" className="h-6 w-6 shrink-0 rounded-[4px] object-contain" />
            <span className="font-mono text-[13px] font-semibold tracking-tight text-[var(--text-primary)] whitespace-nowrap">
              BABEL<span className="hidden min-[420px]:inline"> COMPILER</span>
            </span>
            <span className="hidden sm:inline-block h-3.5 w-px bg-[var(--border-hairline)]" aria-hidden="true" />
            <div className="hidden lg:block">
              <Tabs
                items={NAV_TABS}
                activeId={activeTab}
                onChange={onTabChange}
                ariaLabel="主工作区导航"
                layoutId="header-nav-underline"
                className="border-b-0"
              />
            </div>
          </div>

          <div className="flex shrink-0 items-center gap-1.5 sm:gap-2">
            <div
              role="group"
              aria-label="主题切换"
              className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5"
            >
              {(
                [
                  { id: 'night', label: 'Night', icon: <Sparkles className="hidden sm:block h-3 w-3" aria-hidden="true" /> },
                  { id: 'dark', label: 'Dark', icon: <Moon className="hidden sm:block h-3 w-3" aria-hidden="true" /> },
                  { id: 'light', label: 'Light', icon: <Sun className="hidden sm:block h-3 w-3" aria-hidden="true" /> },
                ] as const
              ).map((opt) => {
                const active = themePref === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    data-theme-option={opt.id}
                    aria-pressed={active}
                    onClick={() => applyThemePref(opt.id)}
                    className={[
                      'inline-flex items-center gap-1 rounded-[3px] px-1.5 py-1 text-xs font-medium transition-colors sm:px-2',
                      active
                        ? 'bg-[var(--bg-surface-2)] text-[var(--text-primary)] border border-[var(--border-hairline)]'
                        : 'text-[var(--text-muted)] hover:text-[var(--text-primary)] border border-transparent',
                    ].join(' ')}
                  >
                    {opt.icon}
                    <span>{opt.label}</span>
                  </button>
                );
              })}
            </div>

            <button
              type="button"
              onClick={() => setPaletteOpen(true)}
              aria-label="打开命令面板"
              className="inline-flex h-7 items-center gap-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-2 font-mono text-xs text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]"
            >
              <Command className="h-3 w-3" aria-hidden="true" />
              <span>K</span>
            </button>

            <button
              type="button"
              onClick={() => setAboutOpen(true)}
              aria-label="关于与海报"
              className="inline-flex h-7 w-7 items-center justify-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]"
            >
              <Info className="h-3.5 w-3.5" aria-hidden="true" />
            </button>
          </div>
        </div>

        {/* Compact mobile/tablet underline rail */}
        <div className="border-t border-[var(--border-subtle)] px-3 sm:px-4 lg:hidden overflow-x-auto">
          <Tabs
            items={NAV_TABS}
            activeId={activeTab}
            onChange={onTabChange}
            ariaLabel="移动端工作区导航"
            layoutId="mobile-nav-underline"
            className="border-b-0"
          />
        </div>
      </header>

      <AuthBanner
        visible={authBannerOpen}
        detail={authBannerDetail}
        onUnlocked={() => {
          setAuthBannerOpen(false);
          setAuthRevision((r) => r + 1);
          void refreshHealth();
        }}
        onDismiss={() => setAuthBannerOpen(false)}
      />

      <main className="relative mx-auto w-full max-w-[1440px] flex-1 px-4 py-5">
        <div
          id={`panel-${activeTab}`}
          role="tabpanel"
          aria-labelledby={`tab-${activeTab}`}
          className="min-w-0"
        >
          {children({ theme: resolvedTheme, health, refreshHealth, authRevision })}
        </div>
      </main>

      <footer className="relative border-t border-[var(--border-hairline)] bg-[var(--bg-surface)]">
        <div className="mx-auto flex min-h-7 max-w-[1440px] flex-wrap items-center justify-between gap-x-4 gap-y-1 px-4 py-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <StatusTag
              tone={serviceOnline === false ? 'error' : 'ok'}
              label={serviceOnline === false ? '服务未响应' : '服务运行中'}
            />
            <span>方案 {activeProfileName}</span>
            <span>代理请求 {requestsTotal.toLocaleString()}</span>
            <span>累计节省 {savedTotal.toLocaleString()} tok</span>
            <StatusTag
              tone={circuitState === 'CLOSED' ? 'neutral' : 'warn'}
              label={`熔断 ${circuitState}`}
            />
          </div>
          <div className="hidden sm:flex items-center gap-3 whitespace-nowrap">
            <span>{typeof window !== 'undefined' ? window.location.host : '127.0.0.1:8080'}</span>
            {health?.version && <span>Babel {health.version}</span>}
          </div>
        </div>
      </footer>

      <CommandPalette open={paletteOpen} onClose={() => setPaletteOpen(false)} commands={commandItems} />
      <AboutPosterModal
        open={aboutOpen}
        onClose={() => setAboutOpen(false)}
        version={health?.version}
        theme={resolvedTheme}
      />
    </div>
  );
}
