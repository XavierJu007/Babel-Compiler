import { useState } from 'react';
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

export default function App({ initialTab = 'proxy' }: AppProps) {
  const [activeTab, setActiveTab] = useState<WorkspaceTabId>(initialTab);

  return (
    <MotionConfig reducedMotion="user">
      <AppShell activeTab={activeTab} onTabChange={setActiveTab}>
        {({ health, authRevision }) => {
          switch (activeTab) {
            case 'proxy':
              return <ProxyView health={health} authRevision={authRevision} />;
            case 'insights':
              return <InsightsView health={health} authRevision={authRevision} />;
            case 'history':
              return <HistoryView health={health} authRevision={authRevision} />;
            case 'compiler':
              return <CompilerView health={health} authRevision={authRevision} />;
            case 'domains':
              return <DomainsView health={health} authRevision={authRevision} />;
            case 'settings':
              return <SettingsView health={health} authRevision={authRevision} />;
          }
        }}
      </AppShell>
    </MotionConfig>
  );
}
