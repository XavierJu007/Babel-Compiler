import { useCallback, useEffect, useState } from 'react';
import { MotionConfig } from 'motion/react';
import AppShell, { type WorkspaceTabId } from './components/layout/AppShell';
import ShortcutsModal from './components/layout/ShortcutsModal';
import { ToastProvider } from './components/ui/ToastProvider';
import { isAnyDialogOpen } from './components/ui/useDialogA11y';
import CompilerView from './views/CompilerView';
import DomainsView from './views/DomainsView';
import HistoryView from './views/HistoryView';
import InsightsView from './views/InsightsView';
import ProxyView from './views/ProxyView';
import SettingsView from './views/SettingsView';

export interface AppProps {
  initialTab?: WorkspaceTabId;
}

const VALID_TABS: readonly WorkspaceTabId[] = [
  'proxy',
  'insights',
  'history',
  'compiler',
  'domains',
  'settings',
];

function parseTabId(raw: unknown): WorkspaceTabId | null {
  if (typeof raw !== 'string') return null;
  const cleaned = raw.replace(/^#\/?/, '').trim().toLowerCase();
  return (VALID_TABS as readonly string[]).includes(cleaned) ? (cleaned as WorkspaceTabId) : null;
}

function isEditableEventTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true;
  return target.isContentEditable;
}

export default function App({ initialTab }: AppProps) {
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  const [activeTab, setActiveTab] = useState<WorkspaceTabId>(() => {
    if (initialTab) return initialTab;
    if (typeof window !== 'undefined') {
      return parseTabId(window.location.hash) ?? 'proxy';
    }
    return 'proxy';
  });

  const navigateToTab = useCallback((rawTab: string) => {
    const nextTab = parseTabId(rawTab);
    if (!nextTab) return;
    setActiveTab(nextTab);
    if (typeof window !== 'undefined' && parseTabId(window.location.hash) !== nextTab) {
      const nextUrl = `${window.location.pathname}${window.location.search}#${nextTab}`;
      window.history.replaceState(null, '', nextUrl);
    }
  }, []);

  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onHashChange = () => {
      const fromHash = parseTabId(window.location.hash);
      if (fromHash) {
        setActiveTab(fromHash);
      }
    };
    window.addEventListener('hashchange', onHashChange);
    return () => window.removeEventListener('hashchange', onHashChange);
  }, []);

  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onOpenSettings = () => {
      navigateToTab('settings');
    };
    const onNavigateTabEvent = (event: Event) => {
      const detail = (event as CustomEvent<unknown>).detail;
      const candidate =
        typeof detail === 'string'
          ? detail
          : detail && typeof detail === 'object' && 'tab' in detail
            ? (detail as { tab?: unknown }).tab
            : null;
      if (candidate) {
        navigateToTab(String(candidate));
      }
    };
    window.addEventListener('babel:open-settings', onOpenSettings);
    window.addEventListener('babel:navigate-tab', onNavigateTabEvent);
    return () => {
      window.removeEventListener('babel:open-settings', onOpenSettings);
      window.removeEventListener('babel:navigate-tab', onNavigateTabEvent);
    };
  }, [navigateToTab]);

  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onKeyDown = (event: KeyboardEvent) => {
      if (isAnyDialogOpen()) return;
      if (event.key !== '?' || event.metaKey || event.ctrlKey || event.altKey) return;
      if (isEditableEventTarget(event.target)) return;
      event.preventDefault();
      setShortcutsOpen((prev) => !prev);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, []);

  return (
    <MotionConfig reducedMotion="user">
      <ToastProvider>
        <AppShell
          activeTab={activeTab}
          onTabChange={navigateToTab}
          onOpenShortcuts={() => setShortcutsOpen((prev) => !prev)}
        >
          {({ health, refreshHealth, authRevision }) => {
            switch (activeTab) {
              case 'proxy':
                return (
                  <ProxyView
                    health={health}
                    authRevision={authRevision}
                    onNavigate={navigateToTab}
                    onRefreshHealth={refreshHealth}
                  />
                );
              case 'insights':
                return <InsightsView health={health} authRevision={authRevision} onNavigate={navigateToTab} />;
              case 'history':
                return <HistoryView health={health} authRevision={authRevision} onNavigate={navigateToTab} />;
              case 'compiler':
                return (
                  <CompilerView
                    health={health}
                    authRevision={authRevision}
                    onNavigate={navigateToTab}
                    onOpenSettings={() => navigateToTab('settings')}
                  />
                );
              case 'domains':
                return <DomainsView health={health} authRevision={authRevision} onNavigate={navigateToTab} />;
              case 'settings':
                return (
                  <SettingsView
                    health={health}
                    authRevision={authRevision}
                    onNavigate={navigateToTab}
                    onRefreshHealth={refreshHealth}
                  />
                );
            }
          }}
        </AppShell>
        <ShortcutsModal open={shortcutsOpen} onClose={() => setShortcutsOpen(false)} />
      </ToastProvider>
    </MotionConfig>
  );
}
