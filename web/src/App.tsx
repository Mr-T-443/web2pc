import { useState } from 'react';
import { ErrorBoundary } from './components/ErrorBoundary';
import { Layout } from './components/Layout';
import { useDashboard } from './hooks/useDashboard';
import type { NavTab } from './types/api';
import { ActivityView } from './views/ActivityView';
import { ApprovalsView } from './views/ApprovalsView';
import { LogsView } from './views/LogsView';
import { OverviewView } from './views/OverviewView';
import { SettingsView } from './views/SettingsView';
import { SystemView } from './views/SystemView';
import { TerminalView } from './views/TerminalView';

export function App() {
  const { state, sseConnected, toasts, theme, toggleTheme, notify, refresh } = useDashboard();
  const [activeTab, setActiveTab] = useState<NavTab>('overview');
  const [copied, setCopied] = useState(false);

  function copyUrl(url: string) {
    if (!url) return;
    void navigator.clipboard.writeText(url).then(() => {
      setCopied(true);
      notify('MCP URL copied to clipboard', 'ok');
      window.setTimeout(() => setCopied(false), 1800);
    });
  }

  if (!state) {
    return (
      <div className="flex h-full items-center justify-center text-sm" style={{ color: 'var(--text-secondary)' }}>
        Connecting to web2pc control plane...
      </div>
    );
  }

  const primaryUrl = state.mcp_url || state.connection_modes.local_mcp_url;

  return (
    <>
      <Layout
        state={state}
        activeTab={activeTab}
        onSelectTab={setActiveTab}
        sseConnected={sseConnected}
        theme={theme}
        onToggleTheme={toggleTheme}
        copied={copied}
        onCopyLink={() => copyUrl(primaryUrl)}
      >
        <ErrorBoundary resetKey={activeTab}>
        {activeTab === 'overview' && (
          <OverviewView
            state={state}
            theme={theme}
            onNotify={notify}
            onRefresh={() => void refresh()}
            onNavigate={setActiveTab}
            onCopyUrl={copyUrl}
          />
        )}
        {activeTab === 'approvals' && (
          <ApprovalsView state={state} onNotify={notify} onRefresh={() => void refresh()} />
        )}
        {activeTab === 'activity' && <ActivityView state={state} onNotify={notify} />}
        {activeTab === 'system' && (
          <SystemView state={state} onNotify={notify} onRefresh={() => void refresh()} />
        )}
        {activeTab === 'terminal' && (
          <TerminalView state={state} onNotify={notify} onRefresh={() => void refresh()} />
        )}
        {activeTab === 'logs' && (
          <LogsView state={state} onNotify={notify} onRefresh={() => void refresh()} />
        )}
        {activeTab === 'settings' && (
          <SettingsView state={state} onNotify={notify} onRefresh={() => void refresh()} />
        )}
        </ErrorBoundary>
      </Layout>

      {toasts.length > 0 && (
        <div className="fixed right-4 bottom-4 z-50 flex flex-col gap-2">
          {toasts.map((t) => (
            <div
              key={t.id}
              className="rounded-lg border px-3.5 py-2 text-xs font-medium shadow-lg"
              style={{
                backgroundColor: 'var(--bg-card)',
                borderColor:
                  t.tone === 'error'
                    ? 'var(--danger)'
                    : t.tone === 'ok'
                      ? 'var(--ok)'
                      : 'var(--accent)',
              }}
            >
              {t.message}
            </div>
          ))}
        </div>
      )}
    </>
  );
}

