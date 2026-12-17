import { Suspense, lazy, useCallback, useEffect, useState } from 'react';
import AppShell from '../components/layout/AppShell';
import ShortcutsModal from '../components/layout/ShortcutsModal';
import ConfirmDialog from '../components/ui/ConfirmDialog';
import Skeleton from '../components/ui/Skeleton';
import { isAnyDialogOpen } from '../components/ui/useDialogA11y';
import { useNavigationDirty } from '../runtime/DraftsContext';
import { isEditableEventTarget, parseTabId, type WorkspaceTabId } from './navigation';
import { AppProviders } from './providers';

// Route-level code splitting for all 6 workspaces (v1.9.0 bundle control)
const ProxyPage = lazy(() => import('../features/proxy/ProxyPage'));
const InsightsPage = lazy(() => import('../features/insights/InsightsPage'));
const HistoryPage = lazy(() => import('../features/history/HistoryPage'));
const CompilerPage = lazy(() => import('../features/compiler/CompilerPage'));
const DomainsPage = lazy(() => import('../features/domains/DomainsPage'));
const SettingsPage = lazy(() => import('../features/settings/SettingsPage'));

export interface AppProps {
  initialTab?: WorkspaceTabId;
}

function WorkspaceFallback() {
  return (
    <div className="babel-hairline-panel p-5" aria-busy="true" aria-label="正在加载工作区">
      <Skeleton lines={6} />
    </div>
  );
}

function AppWorkspaceRouter({ initialTab }: AppProps) {
  const { settingsDirty, domainsDirty } = useNavigationDirty();
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  const [pendingNavTab, setPendingNavTab] = useState<WorkspaceTabId | null>(null);
  const [activeTab, setActiveTab] = useState<WorkspaceTabId>(() => {
    if (initialTab) return initialTab;
    if (typeof window !== 'undefined') {
      return parseTabId(window.location.hash) ?? 'proxy';
    }
    return 'proxy';
  });

  const commitNavigation = useCallback((nextTab: WorkspaceTabId) => {
    setActiveTab(nextTab);
    if (typeof window !== 'undefined' && parseTabId(window.location.hash) !== nextTab) {
      const nextUrl = `${window.location.pathname}${window.location.search}#${nextTab}`;
      window.history.replaceState(null, '', nextUrl);
    }
  }, []);

  const navigateToTab = useCallback(
    (rawTab: string) => {
      const nextTab = parseTabId(rawTab);
      if (!nextTab) return;
      if (nextTab === activeTab) return;
      // P1-05 & S7-UI-06: Prompt confirmation when leaving Settings or Domains with unsaved changes
      if (
        (activeTab === 'settings' && settingsDirty) ||
        (activeTab === 'domains' && domainsDirty)
      ) {
        setPendingNavTab(nextTab);
        return;
      }
      commitNavigation(nextTab);
    },
    [activeTab, commitNavigation, domainsDirty, settingsDirty],
  );

  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onHashChange = () => {
      const fromHash = parseTabId(window.location.hash);
      if (fromHash) {
        navigateToTab(fromHash);
      }
    };
    window.addEventListener('hashchange', onHashChange);
    return () => window.removeEventListener('hashchange', onHashChange);
  }, [navigateToTab]);

  useEffect(() => {
    if (typeof window === 'undefined') return undefined;
    const onOpenSettings = () => {
      commitNavigation('settings');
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
  }, [commitNavigation, navigateToTab]);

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
    <>
      <AppShell
        activeTab={activeTab}
        onTabChange={navigateToTab}
        onOpenShortcuts={() => setShortcutsOpen((prev) => !prev)}
      >
        {({ health, refreshHealth, authRevision }) => (
          <Suspense fallback={<WorkspaceFallback />}>
            {activeTab === 'proxy' && (
              <ProxyPage
                health={health}
                authRevision={authRevision}
                onNavigate={navigateToTab}
                onRefreshHealth={refreshHealth}
              />
            )}
            {activeTab === 'insights' && (
              <InsightsPage health={health} authRevision={authRevision} onNavigate={navigateToTab} />
            )}
            {activeTab === 'history' && (
              <HistoryPage health={health} authRevision={authRevision} onNavigate={navigateToTab} />
            )}
            {activeTab === 'compiler' && (
              <CompilerPage
                health={health}
                authRevision={authRevision}
                onNavigate={navigateToTab}
                onOpenSettings={() => navigateToTab('settings')}
              />
            )}
            {activeTab === 'domains' && (
              <DomainsPage health={health} authRevision={authRevision} onNavigate={navigateToTab} />
            )}
            {activeTab === 'settings' && (
              <SettingsPage
                health={health}
                authRevision={authRevision}
                onNavigate={navigateToTab}
                onRefreshHealth={refreshHealth}
              />
            )}
          </Suspense>
        )}
      </AppShell>

      <ShortcutsModal open={shortcutsOpen} onClose={() => setShortcutsOpen(false)} />

      <ConfirmDialog
        open={pendingNavTab !== null}
        title={
          activeTab === 'domains'
            ? '离开领域库？当前有未保存的词典修改'
            : '离开设置页？当前有未保存的更改'
        }
        description={
          activeTab === 'domains'
            ? '当前领域词典存在未保存的编辑。离开页面将丢失这些未保存的修改，确定继续吗？'
            : '当前配置方案存在未保存的编辑。选择「保留草稿并离开」将在应用内存中暂存你的编辑，返回设置页时可继续保存。'
        }
        confirmLabel={activeTab === 'domains' ? '放弃修改并离开' : '保留草稿并离开'}
        cancelLabel={activeTab === 'domains' ? '留在领域库' : '留在设置页'}
        variant={activeTab === 'domains' ? 'danger' : 'primary'}
        onConfirm={() => {
          if (pendingNavTab) {
            const dest = pendingNavTab;
            setPendingNavTab(null);
            commitNavigation(dest);
          }
        }}
        onCancel={() => setPendingNavTab(null)}
      />
    </>
  );
}

export default function App(props: AppProps) {
  return (
    <AppProviders>
      <AppWorkspaceRouter {...props} />
    </AppProviders>
  );
}
