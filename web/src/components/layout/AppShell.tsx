import React, { Component, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import {
  Activity,
  AlertTriangle,
  BarChart3,
  BatteryCharging,
  BookOpen,
  Command,
  History,
  Info,
  Keyboard,
  Menu,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Settings,
  Sparkles,
  Sun,
  Terminal,
  X,
} from 'lucide-react';
import { subscribeAuthRequired } from '../../api/client';
import type { HealthResponse, ResolvedTheme, ThemePreference } from '../../api/types';
import type { WorkspaceTabId } from '../../app/navigation';
import { CompileElapsedText, useOptionalShellDraftStatus } from '../../runtime/DraftsContext';
import { useLowPower } from '../../runtime/LowPowerContext';
import { RuntimeProvider, useRuntime } from '../../runtime/RuntimeContext';
import OfflineBanner from '../../shared/components/OfflineBanner';
import PersistenceHealthBanner from '../../shared/components/PersistenceHealthBanner';
import { formatClockTime } from '../../shared/formatting/tokens';
import Button from '../ui/Button';
import StatusTag from '../ui/StatusTag';
import { isAnyDialogOpen, useDialogA11y } from '../ui/useDialogA11y';
import AboutPosterModal from './AboutPosterModal';
import AuthBanner from './AuthBanner';
import CommandPalette, { type CommandItem } from './CommandPalette';
import ShortcutsModal from './ShortcutsModal';

export type { WorkspaceTabId };

export const THEME_STORAGE_KEY = 'babel_theme';
export const SIDEBAR_COLLAPSED_KEY = 'babel_sidebar_collapsed';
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

function readInitialSidebarCollapsed(): boolean {
  try {
    return localStorage.getItem(SIDEBAR_COLLAPSED_KEY) === '1';
  } catch {
    return false;
  }
}

function resolveTheme(pref: ThemePreference): ResolvedTheme {
  if (pref === 'system') {
    const prefersLight =
      typeof window !== 'undefined' && window.matchMedia?.('(prefers-color-scheme: light)').matches;
    return prefersLight ? 'light' : 'night';
  }
  return pref;
}

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
  return target.isContentEditable;
}

export interface AppShellProps {
  activeTab: WorkspaceTabId;
  onTabChange: (tab: WorkspaceTabId) => void;
  onOpenShortcuts?: () => void;
  children: (ctx: {
    theme: ResolvedTheme;
    health: HealthResponse | null;
    refreshHealth: () => Promise<void>;
    authRevision: number;
  }) => React.ReactNode;
}

interface NavItem {
  id: WorkspaceTabId;
  label: string;
  icon: React.ReactNode;
}

const NAV_ITEMS: NavItem[] = [
  { id: 'proxy', label: '透明代理', icon: <Activity className="h-4 w-4 shrink-0" aria-hidden="true" /> },
  { id: 'insights', label: '节省看板', icon: <BarChart3 className="h-4 w-4 shrink-0" aria-hidden="true" /> },
  { id: 'history', label: '历史记录', icon: <History className="h-4 w-4 shrink-0" aria-hidden="true" /> },
  { id: 'compiler', label: '提示词编译', icon: <Terminal className="h-4 w-4 shrink-0" aria-hidden="true" /> },
  { id: 'domains', label: '领域库', icon: <BookOpen className="h-4 w-4 shrink-0" aria-hidden="true" /> },
  { id: 'settings', label: '设置', icon: <Settings className="h-4 w-4 shrink-0" aria-hidden="true" /> },
];

const THEME_BUTTONS = [
  { id: 'night', label: 'Night', icon: <Sparkles className="h-3 w-3 shrink-0" aria-hidden="true" /> },
  { id: 'dark', label: 'Dark', icon: <Moon className="h-3 w-3 shrink-0" aria-hidden="true" /> },
  { id: 'light', label: 'Light', icon: <Sun className="h-3 w-3 shrink-0" aria-hidden="true" /> },
] as const;

interface WorkspaceErrorBoundaryProps {
  activeTab: WorkspaceTabId;
  onReturnToProxy: () => void;
  children: React.ReactNode;
}

interface WorkspaceErrorBoundaryState {
  hasError: boolean;
  errorMessage: string;
  retryKey: number;
}

class WorkspaceErrorBoundary extends Component<WorkspaceErrorBoundaryProps, WorkspaceErrorBoundaryState> {
  state: WorkspaceErrorBoundaryState = { hasError: false, errorMessage: '', retryKey: 0 };

  static getDerivedStateFromError(error: Error): Partial<WorkspaceErrorBoundaryState> {
    return {
      hasError: true,
      errorMessage: error?.message || '未知渲染错误',
    };
  }

  private handleRetry = () => {
    this.setState((prev) => ({
      hasError: false,
      errorMessage: '',
      retryKey: prev.retryKey + 1,
    }));
  };

  private handleReturnToProxy = () => {
    this.setState((prev) => ({
      hasError: false,
      errorMessage: '',
      retryKey: prev.retryKey + 1,
    }));
    if (this.props.activeTab !== 'proxy') {
      this.props.onReturnToProxy();
    }
  };

  render() {
    if (this.state.hasError) {
      return (
        <div role="alert" className="babel-hairline-panel mx-auto my-6 max-w-xl space-y-3 p-5">
          <div className="flex items-start gap-2.5">
            <span className="mt-0.5 inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[4px] border border-[var(--status-error)] bg-[var(--status-error-tint)] text-[var(--status-error)]">
              <AlertTriangle className="h-4 w-4" aria-hidden="true" />
            </span>
            <div className="min-w-0 space-y-1">
              <h2 className="m-0 text-[15px] font-semibold text-[var(--text-primary)]">视图渲染异常</h2>
              <p className="m-0 text-xs leading-relaxed text-[var(--text-secondary)]">
                当前工作区渲染遇到意外错误，侧边栏导航与后台代理服务不受影响。
              </p>
              {this.state.errorMessage && (
                <pre className="m-0 mt-2 overflow-x-auto rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] px-2.5 py-2 font-mono text-xs text-[var(--status-error)]">
                  {this.state.errorMessage}
                </pre>
              )}
            </div>
          </div>
          <div className="flex flex-wrap items-center justify-end gap-2 border-t border-[var(--border-subtle)] pt-3">
            <Button size="sm" variant="secondary" onClick={this.handleRetry}>
              重试当前视图
            </Button>
            <Button size="sm" variant="primary" onClick={this.handleReturnToProxy}>
              返回透明代理
            </Button>
          </div>
        </div>
      );
    }

    return <React.Fragment key={this.state.retryKey}>{this.props.children}</React.Fragment>;
  }
}

function AppShellInner({ activeTab, onTabChange, onOpenShortcuts, children }: AppShellProps) {
  const runtime = useRuntime();
  const { lowPower, toggleLowPower } = useLowPower();
  const shellDraftStatus = useOptionalShellDraftStatus();

  const [themePref, setThemePref] = useState<ThemePreference>(readInitialThemePreference);
  const [resolvedTheme, setResolvedTheme] = useState<ResolvedTheme>(() => resolveTheme(readInitialThemePreference()));
  const [collapsed, setCollapsed] = useState<boolean>(readInitialSidebarCollapsed);
  const [mobileDrawerOpen, setMobileDrawerOpen] = useState(false);
  const [authBannerOpen, setAuthBannerOpen] = useState(false);
  const [authBannerDetail, setAuthBannerDetail] = useState('');
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [aboutOpen, setAboutOpen] = useState(false);
  const [localShortcutsOpen, setLocalShortcutsOpen] = useState(false);
  const navTabRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const mobileNavTabRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const mobileDrawerRef = useRef<HTMLElement>(null);

  const openShortcuts = useCallback(() => {
    if (onOpenShortcuts) {
      onOpenShortcuts();
    } else {
      setLocalShortcutsOpen((prev) => !prev);
    }
  }, [onOpenShortcuts]);

  const toggleCollapsed = useCallback(() => {
    setCollapsed((prev) => {
      const next = !prev;
      try {
        localStorage.setItem(SIDEBAR_COLLAPSED_KEY, next ? '1' : '0');
      } catch {
        // Ignore storage write errors.
      }
      return next;
    });
  }, []);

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
    if (typeof window !== 'undefined') {
      window.dispatchEvent(
        new CustomEvent('babel:theme-change', {
          detail: { preference: next, resolved: nextResolved },
        }),
      );
    }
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

  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onThemeChange = (event: Event) => {
      const detail = (event as CustomEvent<{ preference?: unknown; resolved?: unknown }>).detail;
      const rawPref = detail?.preference;
      if (typeof rawPref === 'string' && (THEME_OPTIONS as string[]).includes(rawPref)) {
        const nextPref = rawPref as ThemePreference;
        const nextResolved =
          detail?.resolved === 'night' || detail?.resolved === 'dark' || detail?.resolved === 'light'
            ? detail.resolved
            : resolveTheme(nextPref);
        setThemePref((prev) => (prev === nextPref ? prev : nextPref));
        setResolvedTheme((prev) => (prev === nextResolved ? prev : nextResolved));
        document.documentElement.setAttribute('data-theme', nextResolved);
      }
    };
    const onAuthChange = (event: Event) => {
      const detail = (event as CustomEvent<{ hasToken?: unknown }>).detail;
      if (detail?.hasToken) {
        setAuthBannerOpen(false);
        setAuthBannerDetail('');
      }
    };
    window.addEventListener('babel:theme-change', onThemeChange);
    window.addEventListener('babel:auth-change', onAuthChange);
    return () => {
      window.removeEventListener('babel:theme-change', onThemeChange);
      window.removeEventListener('babel:auth-change', onAuthChange);
    };
  }, []);

  useEffect(() => {
    return subscribeAuthRequired((payload) => {
      setAuthBannerDetail(payload.detail);
      setAuthBannerOpen(true);
    });
  }, []);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (isAnyDialogOpen()) return;
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault();
        setPaletteOpen((prev) => !prev);
        return;
      }
      if (event.key === '[' && !event.metaKey && !event.ctrlKey && !event.altKey && !isEditableTarget(event.target)) {
        event.preventDefault();
        toggleCollapsed();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [toggleCollapsed]);

  const closeMobileDrawer = useCallback(() => {
    setMobileDrawerOpen(false);
  }, []);

  useDialogA11y({
    open: mobileDrawerOpen,
    containerRef: mobileDrawerRef,
    onClose: closeMobileDrawer,
  });

  const handleNavKeyDown = (
    event: React.KeyboardEvent<HTMLButtonElement>,
    index: number,
    isMobile = false,
  ) => {
    let nextIndex: number | null = null;
    if (event.key === 'ArrowDown') nextIndex = (index + 1) % NAV_ITEMS.length;
    else if (event.key === 'ArrowUp') nextIndex = (index - 1 + NAV_ITEMS.length) % NAV_ITEMS.length;
    else if (event.key === 'Home') nextIndex = 0;
    else if (event.key === 'End') nextIndex = NAV_ITEMS.length - 1;

    if (nextIndex === null) return;
    event.preventDefault();
    onTabChange(NAV_ITEMS[nextIndex].id);
    (isMobile ? mobileNavTabRefs : navTabRefs).current[nextIndex]?.focus();
  };

  const commandItems = useMemo<CommandItem[]>(
    () => [
      ...NAV_ITEMS.map((tab) => ({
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
        id: 'toggle-low-power',
        group: '性能',
        label: lowPower ? '关闭低功耗模式' : '开启低功耗模式',
        keywords: 'low power performance 3d animation',
        onSelect: toggleLowPower,
      },
      {
        id: 'toggle-sidebar',
        group: '视图',
        label: collapsed ? '展开左侧导航栏' : '收起左侧导航栏',
        keywords: 'sidebar collapse toggle rail',
        shortcut: '[',
        onSelect: toggleCollapsed,
      },
      {
        id: 'open-shortcuts',
        group: '系统',
        label: '查看键盘快捷键指南',
        keywords: 'shortcuts keyboard help',
        shortcut: '?',
        onSelect: openShortcuts,
      },
      {
        id: 'open-about',
        group: '系统',
        label: '查看 Babel Compiler 海报与 CLI 速查',
        keywords: 'about poster cli',
        onSelect: () => setAboutOpen(true),
      },
    ],
    [onTabChange, applyThemePref, lowPower, toggleLowPower, collapsed, toggleCollapsed, openShortcuts],
  );

  const health = runtime.health;
  const isOffline = runtime.isOffline;
  const logoSrc = resolvedTheme === 'light' ? '/assets/babel-logo-light.png' : '/assets/babel-logo-dark.png';
  const circuitState = health?.circuit?.state || 'CLOSED';
  const requestsTotal = Number(health?.metrics?.requests_total ?? 0);
  const savedTotal = Number(health?.metrics?.adopted_saved_tokens_total ?? 0);
  const activeProfileName = health?.profile?.name || '—';

  const { refreshHealth: runtimeRefreshHealth } = runtime;
  const refreshHealthVoid = useCallback(async () => {
    await runtimeRefreshHealth();
  }, [runtimeRefreshHealth]);

  const renderNavList = (isCollapsed: boolean, idPrefix = '', onAfterSelect?: () => void) => {
    const isMobile = Boolean(idPrefix);
    return (
      <div
        role="tablist"
        aria-orientation="vertical"
        aria-label="主工作区列表"
        className="flex flex-col gap-0.5 px-2 py-2.5"
      >
        {NAV_ITEMS.map((item, idx) => {
          const selected = item.id === activeTab;
          const showCompileActiveDot = item.id === 'compiler' && shellDraftStatus?.compileStartedAt != null;
          const showSettingsDirtyDot = item.id === 'settings' && Boolean(shellDraftStatus?.settingsDirty);

          return (
            <button
              key={item.id}
              ref={(el) => {
                if (isMobile) {
                  mobileNavTabRefs.current[idx] = el;
                } else {
                  navTabRefs.current[idx] = el;
                }
              }}
              id={`${idPrefix}tab-${item.id}`}
              role="tab"
              type="button"
              aria-selected={selected}
              aria-controls={`panel-${item.id}`}
              tabIndex={selected ? 0 : -1}
              title={isCollapsed ? item.label : undefined}
              onClick={() => {
                onTabChange(item.id);
                onAfterSelect?.();
              }}
              onKeyDown={(event) => handleNavKeyDown(event, idx, isMobile)}
              className={[
                'group relative flex items-center rounded-[4px] border text-[13px] font-medium transition-colors duration-150',
                isCollapsed ? 'h-9 justify-center px-0' : 'h-8 gap-2.5 px-2.5',
                selected
                  ? 'border-[var(--border-hairline)] bg-[var(--accent-tint)] text-[var(--text-primary)]'
                  : 'border-transparent text-[var(--text-muted)] hover:bg-[var(--bg-surface-2)] hover:text-[var(--text-primary)]',
              ].join(' ')}
            >
              {selected && (
                <span
                  className="absolute top-1.5 bottom-1.5 left-0 w-[2px] rounded-r-[1px] bg-[var(--accent-primary)]"
                  aria-hidden="true"
                />
              )}
              <span className={selected ? 'text-[var(--accent-fg)]' : ''}>{item.icon}</span>
              <span className={isCollapsed ? 'sr-only' : 'flex-1 truncate text-left'}>{item.label}</span>
              {!isCollapsed && showCompileActiveDot && (
                <span
                  className="font-mono text-xs text-[var(--accent-cyan)] tabular-nums"
                  title="后台正在编译"
                >
                  <CompileElapsedText
                    startedAt={shellDraftStatus?.compileStartedAt ?? null}
                    decimals={0}
                    intervalMs={1000}
                  />
                </span>
              )}
              {!isCollapsed && showSettingsDirtyDot && (
                <span
                  className="h-1.5 w-1.5 shrink-0 rounded-[1.5px] bg-[var(--status-warn)]"
                  title="存在未保存更改"
                  aria-label="存在未保存更改"
                />
              )}
            </button>
          );
        })}
      </div>
    );
  };

  const renderThemeGroup = (isCollapsed: boolean) => (
    <div
      role="group"
      aria-label="主题切换"
      className={[
        'rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-inset)] p-0.5',
        isCollapsed ? 'flex flex-col gap-0.5' : 'grid grid-cols-3 gap-0.5',
      ].join(' ')}
    >
      {THEME_BUTTONS.map((opt) => {
        const active = themePref === opt.id;
        return (
          <button
            key={opt.id}
            type="button"
            data-theme-option={opt.id}
            aria-pressed={active}
            aria-label={opt.label}
            title={opt.label}
            onClick={() => applyThemePref(opt.id)}
            className={[
              'inline-flex items-center justify-center gap-1 rounded-[3px] py-1 text-xs font-medium transition-colors',
              isCollapsed ? 'h-6 px-0' : 'px-1.5',
              active
                ? 'border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-primary)]'
                : 'border border-transparent text-[var(--text-muted)] hover:text-[var(--text-primary)]',
            ].join(' ')}
          >
            {opt.icon}
            <span className={isCollapsed ? 'sr-only' : ''}>{opt.label}</span>
          </button>
        );
      })}
    </div>
  );

  const renderRailFooter = (isCollapsed: boolean, onAfterAction?: () => void) => (
    <div className="mt-auto space-y-2 border-t border-[var(--border-hairline)] p-2">
      <div className={isCollapsed ? 'flex flex-col gap-1' : 'space-y-1'}>
        <button
          type="button"
          onClick={() => {
            onAfterAction?.();
            setPaletteOpen(true);
          }}
          aria-label="打开命令面板"
          title={isCollapsed ? '命令面板 (⌘K)' : undefined}
          className={[
            'flex w-full items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-xs text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]',
            isCollapsed ? 'h-7 justify-center px-0' : 'h-7 justify-between px-2',
          ].join(' ')}
        >
          <span className="inline-flex items-center gap-1.5">
            <Command className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            {!isCollapsed && <span>命令面板</span>}
          </span>
          {!isCollapsed && <kbd className="font-mono text-xs text-[var(--text-muted)]">⌘K</kbd>}
        </button>

        {/* Explicit Low-Power Mode toggle */}
        <button
          type="button"
          onClick={toggleLowPower}
          aria-pressed={lowPower}
          aria-label="切换低功耗模式"
          title={isCollapsed ? (lowPower ? '低功耗模式已开启' : '开启低功耗模式') : undefined}
          className={[
            'flex w-full items-center rounded-[4px] border text-xs transition-colors',
            isCollapsed ? 'h-7 justify-center px-0' : 'h-7 justify-between px-2',
            lowPower
              ? 'border-[var(--status-ok-border,var(--border-hairline))] bg-[var(--status-ok-tint)] text-[var(--status-ok)]'
              : 'border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]',
          ].join(' ')}
        >
          <span className="inline-flex items-center gap-1.5">
            <BatteryCharging className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            {!isCollapsed && <span>低功耗模式</span>}
          </span>
          {!isCollapsed && <span className="font-mono text-xs">{lowPower ? '开' : '关'}</span>}
        </button>

        <div className={isCollapsed ? 'flex flex-col gap-1' : 'grid grid-cols-2 gap-1'}>
          <button
            type="button"
            onClick={() => {
              onAfterAction?.();
              openShortcuts();
            }}
            aria-label="快捷键参考"
            title={isCollapsed ? '快捷键参考 (?)' : undefined}
            className={[
              'flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-xs text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]',
              isCollapsed ? 'h-7 w-full justify-center px-0' : 'h-7 justify-between px-2',
            ].join(' ')}
          >
            <span className="inline-flex items-center gap-1.5">
              <Keyboard className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              {!isCollapsed && <span>快捷键</span>}
            </span>
            {!isCollapsed && <kbd className="font-mono text-xs text-[var(--text-muted)]">?</kbd>}
          </button>

          <button
            type="button"
            onClick={() => {
              onAfterAction?.();
              setAboutOpen(true);
            }}
            aria-label="关于与海报"
            title={isCollapsed ? '关于 Babel' : undefined}
            className={[
              'flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-xs text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]',
              isCollapsed ? 'h-7 w-full justify-center px-0' : 'h-7 gap-1.5 px-2',
            ].join(' ')}
          >
            <Info className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
            {!isCollapsed && <span>关于</span>}
          </button>
        </div>
      </div>

      {renderThemeGroup(isCollapsed)}

      {/* Compact status strip (unified RuntimeState — NEVER shows stale CLOSED when offline!) */}
      <div
        className={[
          'border-t border-[var(--border-subtle)] pt-2 font-mono text-xs text-[var(--text-muted)] tabular-nums',
          isCollapsed ? 'flex flex-col items-center gap-1.5' : 'space-y-1',
        ].join(' ')}
      >
        {isCollapsed ? (
          <span
            className={`h-2 w-2 rounded-[1px] ${
              isOffline
                ? 'bg-[var(--status-error)]'
                : runtime.connection === 'degraded'
                  ? 'bg-[var(--status-degraded)]'
                  : 'bg-[var(--status-ok)]'
            }`}
            title={isOffline ? '服务已断开' : `运行中 · 方案 ${activeProfileName}`}
            aria-label={isOffline ? '服务已断开' : '服务运行中'}
          />
        ) : (
          <>
            <div className="flex items-center justify-between gap-1.5">
              <span className="inline-flex items-center gap-1.5 text-[var(--text-secondary)]">
                <span
                  className={`h-1.5 w-1.5 rounded-[1px] ${
                    isOffline
                      ? 'bg-[var(--status-error)]'
                      : runtime.connection === 'degraded'
                        ? 'bg-[var(--status-degraded)]'
                        : 'bg-[var(--status-ok)]'
                  }`}
                  aria-hidden="true"
                />
                <span>{isOffline ? '已断开' : runtime.connection === 'degraded' ? '降级' : '运行中'}</span>
              </span>
              {!isOffline && (
                <span
                  className={
                    circuitState === 'CLOSED' ? 'text-[var(--text-muted)]' : 'text-[var(--status-degraded)]'
                  }
                >
                  熔断 {circuitState}
                </span>
              )}
            </div>
            <div className="truncate text-[var(--text-muted)]" title={`当前方案 ${activeProfileName}`}>
              方案 {activeProfileName}
            </div>
          </>
        )}
      </div>
    </div>
  );

  const mobileDrawer =
    mobileDrawerOpen &&
    typeof document !== 'undefined' &&
    createPortal(
      <div className="fixed inset-0 z-50 flex md:hidden" onClick={() => setMobileDrawerOpen(false)}>
        <div className="fixed inset-0 bg-black/60" aria-hidden="true" />
        <aside
          ref={mobileDrawerRef}
          role="dialog"
          aria-modal="true"
          aria-label="移动端工作区导航"
          onClick={(e) => e.stopPropagation()}
          className="relative z-10 flex h-full w-[260px] max-w-[85vw] flex-col border-r border-[var(--border-strong)] bg-[var(--bg-surface)] shadow-[var(--shadow-popover)]"
        >
          <div className="flex h-12 items-center justify-between border-b border-[var(--border-hairline)] px-3">
            <div className="flex items-center gap-2">
              <img src={logoSrc} alt="Babel Compiler" className="h-6 w-6 shrink-0 rounded-[4px] object-contain" />
              <span className="font-mono text-[13px] font-semibold tracking-tight text-[var(--text-primary)]">
                BABEL COMPILER
              </span>
            </div>
            <button
              type="button"
              onClick={() => setMobileDrawerOpen(false)}
              aria-label="关闭导航菜单"
              className="inline-flex h-7 w-7 items-center justify-center rounded-[4px] border border-transparent text-[var(--text-muted)] hover:border-[var(--border-hairline)] hover:text-[var(--text-primary)]"
            >
              <X className="h-4 w-4" aria-hidden="true" />
            </button>
          </div>
          <nav aria-label="移动端工作区菜单" className="flex-1 overflow-y-auto">
            {renderNavList(false, 'mobile-', () => setMobileDrawerOpen(false))}
          </nav>
          {renderRailFooter(false, () => setMobileDrawerOpen(false))}
        </aside>
      </div>,
      document.body,
    );

  return (
    <div className="relative flex min-h-screen bg-[var(--bg-canvas)] text-[var(--text-primary)]">
      {/* Zero background decorative 3D canvas — Three.js is strictly on-demand inside ProxyLatticeShowcase */}

      {/* Desktop Collapsible Left Rail (>=768px) */}
      <aside
        aria-label="工作区侧边栏"
        data-sidebar-collapsed={collapsed ? 'true' : 'false'}
        className={[
          'relative z-20 hidden shrink-0 flex-col border-r border-[var(--border-hairline)] bg-[var(--bg-surface)]/95 backdrop-blur-sm transition-[width] duration-150 ease-out md:sticky md:top-0 md:flex md:h-screen',
          collapsed ? 'md:w-[56px]' : 'md:w-[220px]',
        ].join(' ')}
      >
        <div
          className={[
            'flex h-12 shrink-0 items-center border-b border-[var(--border-hairline)]',
            collapsed ? 'justify-center px-1.5' : 'justify-between px-3',
          ].join(' ')}
        >
          {!collapsed && (
            <div className="flex min-w-0 items-center gap-2">
              <img src={logoSrc} alt="Babel Compiler" className="h-6 w-6 shrink-0 rounded-[4px] object-contain" />
              <span className="truncate font-mono text-[13px] font-semibold tracking-tight text-[var(--text-primary)]">
                BABEL COMPILER
              </span>
            </div>
          )}
          <button
            type="button"
            onClick={toggleCollapsed}
            aria-label={collapsed ? '展开侧边栏' : '收起侧边栏'}
            aria-expanded={!collapsed}
            title={collapsed ? '展开侧边栏 ([)' : '收起侧边栏 ([)'}
            className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[4px] border border-transparent text-[var(--text-muted)] hover:border-[var(--border-hairline)] hover:bg-[var(--bg-surface-2)] hover:text-[var(--text-primary)]"
          >
            {collapsed ? (
              <PanelLeftOpen className="h-4 w-4" aria-hidden="true" />
            ) : (
              <PanelLeftClose className="h-4 w-4" aria-hidden="true" />
            )}
          </button>
        </div>

        <nav aria-label="主工作区导航" className="flex-1 overflow-y-auto">
          {renderNavList(collapsed, '')}
        </nav>

        {renderRailFooter(collapsed)}
      </aside>

      {/* Main Column */}
      <div className="flex min-w-0 flex-1 flex-col">
        {/* Mobile Header (<768px) with inline connection status dot */}
        <header className="sticky top-0 z-30 flex h-12 items-center justify-between gap-2 border-b border-[var(--border-hairline)] bg-[var(--bg-surface)]/95 px-3 backdrop-blur-sm md:hidden">
          <div className="flex min-w-0 items-center gap-2">
            <button
              type="button"
              onClick={() => setMobileDrawerOpen(true)}
              aria-label="打开导航菜单"
              aria-expanded={mobileDrawerOpen}
              className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] text-[var(--text-secondary)]"
            >
              <Menu className="h-4 w-4" aria-hidden="true" />
            </button>
            <img src={logoSrc} alt="Babel Compiler" className="h-6 w-6 shrink-0 rounded-[4px] object-contain" />
            <span className="whitespace-nowrap font-mono text-[13px] font-semibold tracking-tight text-[var(--text-primary)]">
              BABEL<span className="hidden min-[420px]:inline"> COMPILER</span>
            </span>
          </div>

          <div className="flex shrink-0 items-center gap-1.5">
            <StatusTag
              tone={isOffline ? 'error' : runtime.connection === 'degraded' ? 'degraded' : 'ok'}
              label={isOffline ? '已断开' : runtime.connection === 'degraded' ? '降级' : '在线'}
            />
            <button
              type="button"
              onClick={() => setPaletteOpen(true)}
              aria-label="打开移动端命令面板"
              className="inline-flex h-7 items-center gap-1 rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] px-2 font-mono text-xs text-[var(--text-secondary)]"
            >
              <Command className="h-3 w-3" aria-hidden="true" />
              <span>K</span>
            </button>
            <button
              type="button"
              onClick={openShortcuts}
              aria-label="打开移动端快捷键"
              className="inline-flex h-7 w-7 items-center justify-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-surface-2)] font-mono text-xs text-[var(--text-secondary)]"
            >
              ?
            </button>
          </div>
        </header>

        <AuthBanner
          visible={authBannerOpen}
          detail={authBannerDetail}
          onUnlocked={() => {
            setAuthBannerOpen(false);
            runtime.bumpAuthRevision();
            void runtime.refreshHealth();
          }}
          onDismiss={() => setAuthBannerOpen(false)}
        />

        {/* P1-02 Authoritative Offline Banner */}
        <OfflineBanner />
        {/* R2-P2-10 Persistence Health Alert */}
        <PersistenceHealthBanner />

        <main className="relative mx-auto w-full max-w-[1440px] flex-1 px-4 py-4">
          <div
            id={`panel-${activeTab}`}
            role="tabpanel"
            aria-labelledby={`tab-${activeTab}`}
            className="min-w-0"
          >
            <WorkspaceErrorBoundary
              key={activeTab}
              activeTab={activeTab}
              onReturnToProxy={() => onTabChange('proxy')}
            >
              {children({
                theme: resolvedTheme,
                health,
                refreshHealth: refreshHealthVoid,
                authRevision: runtime.authRevision,
              })}
            </WorkspaceErrorBoundary>
          </div>
        </main>

        <footer className="relative border-t border-[var(--border-hairline)] bg-[var(--bg-surface)]">
          <div className="mx-auto flex min-h-7 max-w-[1440px] flex-wrap items-center justify-between gap-x-4 gap-y-1 px-4 py-1 font-mono text-xs text-[var(--text-muted)] tabular-nums">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <StatusTag
                tone={isOffline ? 'error' : runtime.connection === 'degraded' ? 'degraded' : 'ok'}
                label={isOffline ? '服务已断开' : runtime.connection === 'degraded' ? '服务降级' : '服务运行中'}
              />
              <span>方案 {activeProfileName}</span>
              {isOffline ? (
                <span>
                  数据已过期（最后同步 {formatClockTime(runtime.lastUpdatedAt)}）
                </span>
              ) : (
                <>
                  <span>代理请求 {requestsTotal.toLocaleString()}</span>
                  <span>累计节省 {savedTotal.toLocaleString()} tok</span>
                  <StatusTag
                    tone={circuitState === 'CLOSED' ? 'neutral' : 'degraded'}
                    label={`熔断 ${circuitState}`}
                  />
                </>
              )}
            </div>
            <div className="hidden items-center gap-3 whitespace-nowrap sm:flex">
              <span>{typeof window !== 'undefined' ? window.location.host : '127.0.0.1:8080'}</span>
              {health?.version && <span>Babel {health.version}</span>}
              {health?.update_check?.update_available && health.update_check.latest_version && (
                <button
                  type="button"
                  data-testid="footer-update-hint"
                  onClick={() => setAboutOpen(true)}
                  title="查看升级说明（babel upgrade）"
                  className="inline-flex items-center rounded-[4px] border border-[var(--border-hairline)] bg-[var(--status-info-tint)] px-1.5 py-0.5 font-mono text-xs text-[var(--status-info)] transition-colors hover:border-[var(--border-strong)]"
                >
                  可升级 {health.update_check.latest_version}
                </button>
              )}
            </div>
          </div>
        </footer>
      </div>

      {mobileDrawer}
      <CommandPalette open={paletteOpen} onClose={() => setPaletteOpen(false)} commands={commandItems} />
      <AboutPosterModal
        open={aboutOpen}
        onClose={() => setAboutOpen(false)}
        version={health?.version}
        updateCheck={health?.update_check}
        theme={resolvedTheme}
      />
      {!onOpenShortcuts && (
        <ShortcutsModal open={localShortcutsOpen} onClose={() => setLocalShortcutsOpen(false)} />
      )}
    </div>
  );
}

export default function AppShell(props: AppShellProps) {
  const runtime = useRuntime();
  if (runtime.isProvided) {
    return <AppShellInner {...props} />;
  }
  return (
    <RuntimeProvider>
      <AppShellInner {...props} />
    </RuntimeProvider>
  );
}
