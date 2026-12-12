import { useCallback, useEffect, useState } from 'react';
import { MotionConfig } from 'motion/react';
import AppShell, { type WorkspaceTabId } from './components/layout/AppShell';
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

export default function App({ initialTab }: AppProps) {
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

  return (
    <MotionConfig reducedMotion="user">
      <AppShell activeTab={activeTab} onTabChange={navigateToTab}>
        {({ health, authRevision }) => {
          switch (activeTab) {
            case 'proxy':
              return <ProxyView health={health} authRevision={authRevision} onNavigate={navigateToTab} />;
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
              return <SettingsView health={health} authRevision={authRevision} onNavigate={navigateToTab} />;
          }
        }}
      </AppShell>
    </MotionConfig>
  );
}
