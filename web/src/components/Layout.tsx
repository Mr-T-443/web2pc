import type { ReactNode } from 'react';
import {
  Activity,
  Check,
  Copy,
  Cpu,
  FileText,
  LayoutDashboard,
  Moon,
  Settings as SettingsIcon,
  ShieldAlert,
  Sun,
  Terminal,
  Wifi,
  WifiOff,
} from 'lucide-react';
import type { DashboardState, NavTab } from '../types/api';

interface LayoutProps {
  state: DashboardState;
  activeTab: NavTab;
  onSelectTab: (tab: NavTab) => void;
  sseConnected: boolean;
  theme: 'dark' | 'light';
  onToggleTheme: () => void;
  copied: boolean;
  onCopyLink: () => void;
  children: ReactNode;
}

const NAV_ITEMS: Array<{ id: NavTab; label: string; icon: typeof LayoutDashboard }> = [
  { id: 'overview', label: 'Overview', icon: LayoutDashboard },
  { id: 'approvals', label: 'Approvals & Safety', icon: ShieldAlert },
  { id: 'activity', label: 'MCP Activity', icon: Activity },
  { id: 'system', label: 'System & Cache', icon: Cpu },
  { id: 'terminal', label: 'Clients & Terminal', icon: Terminal },
  { id: 'logs', label: 'Diagnostic Logs', icon: FileText },
  { id: 'settings', label: 'Settings & SSH', icon: SettingsIcon },
];

export function Layout({
  state,
  activeTab,
  onSelectTab,
  sseConnected,
  theme,
  onToggleTheme,
  copied,
  onCopyLink,
  children,
}: LayoutProps) {
  const mode = state.settings.mode;
  const modeStyle =
    mode === 'yolo'
      ? { bg: 'rgba(239,68,68,0.16)', fg: '#f87171', border: 'rgba(239,68,68,0.4)' }
      : mode === 'permission'
        ? { bg: 'rgba(245,158,11,0.16)', fg: '#fbbf24', border: 'rgba(245,158,11,0.4)' }
        : { bg: 'rgba(56,189,248,0.16)', fg: '#38bdf8', border: 'rgba(56,189,248,0.4)' };

  const activeExecs = state.execs.filter((e) => e.status === 'running').length;

  return (
    <div className="flex h-full w-full overflow-hidden">
      <aside
        className="hidden w-60 shrink-0 flex-col border-r md:flex"
        style={{ backgroundColor: 'var(--bg-sidebar)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="flex items-center gap-2.5 border-b px-5 py-4" style={{ borderColor: 'var(--border-subtle)' }}>
          <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-sky-500/15 font-mono-code text-sm font-bold text-sky-400">
            W2
          </div>
          <div className="min-w-0">
            <div className="text-sm font-semibold tracking-tight">web2pc</div>
            <div className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
              v{state.version} · {state.platform}
            </div>
          </div>
        </div>

        <nav className="flex-1 space-y-1 overflow-y-auto p-3">
          {NAV_ITEMS.map(({ id, label, icon: Icon }) => {
            const active = activeTab === id;
            const badge =
              id === 'approvals'
                ? state.pending.length
                : id === 'terminal'
                  ? activeExecs
                  : 0;
            return (
              <button
                key={id}
                type="button"
                onClick={() => onSelectTab(id)}
                className="flex w-full items-center justify-between rounded-lg px-3 py-2 text-left text-sm font-medium transition-colors cursor-pointer"
                style={{
                  backgroundColor: active ? 'rgba(56, 189, 248, 0.12)' : 'transparent',
                  color: active ? 'var(--accent)' : 'var(--text-secondary)',
                }}
              >
                <span className="flex items-center gap-2.5">
                  <Icon className="h-4 w-4 shrink-0" />
                  {label}
                </span>
                {badge > 0 && (
                  <span
                    className={`rounded-full px-2 py-0.5 text-[11px] font-bold tabular-nums ${
                      id === 'approvals'
                        ? 'bg-amber-500/20 text-amber-400'
                        : 'bg-sky-500/20 text-sky-400'
                    }`}
                  >
                    {badge}
                  </span>
                )}
              </button>
            );
          })}
        </nav>

        <div className="border-t p-3 text-xs" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
          <div className="truncate font-mono-code" title={state.settings.project_root}>
            {state.settings.project_root}
          </div>
          <div className="mt-1 flex items-center justify-between tabular-nums">
            <span className="truncate">{state.host_info.static.hostname || 'local'}</span>
            <span>PID {state.runtime.pid}</span>
          </div>
        </div>
      </aside>

      <div className="flex min-w-0 flex-1 flex-col overflow-hidden">
        <header
          className="flex shrink-0 flex-wrap items-center justify-between gap-3 border-b px-4 py-3 sm:px-6"
          style={{ backgroundColor: 'var(--bg-sidebar)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="flex items-center gap-3">
            <select
              aria-label="Navigate section"
              value={activeTab}
              onChange={(e) => onSelectTab(e.target.value as NavTab)}
              className="rounded-lg border px-2.5 py-1.5 text-sm md:hidden"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-strong)' }}
            >
              {NAV_ITEMS.map((item) => (
                <option key={item.id} value={item.id}>
                  {item.label}
                </option>
              ))}
            </select>

            <span
              className="rounded-full border px-2.5 py-0.5 text-xs font-bold uppercase tracking-wide"
              style={{ backgroundColor: modeStyle.bg, color: modeStyle.fg, borderColor: modeStyle.border }}
            >
              {mode}
            </span>

            <span
              className="flex items-center gap-1.5 text-xs font-medium"
              style={{ color: sseConnected ? 'var(--ok)' : 'var(--warn)' }}
            >
              {sseConnected ? <Wifi className="h-3.5 w-3.5" /> : <WifiOff className="h-3.5 w-3.5" />}
              {sseConnected ? 'Live Stream' : 'Reconnecting'}
            </span>

            <span
              className="hidden items-center gap-1.5 rounded-full border px-2.5 py-0.5 font-mono-code text-[11px] sm:inline-flex"
              style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-secondary)' }}
            >
              Tunnel: {state.tunnel.status}
            </span>
          </div>

          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onCopyLink}
              disabled={!state.mcp_url && !state.connection_modes.local_mcp_url}
              className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-semibold transition hover:opacity-90 disabled:opacity-40 cursor-pointer"
              style={{ backgroundColor: 'var(--accent-strong)', borderColor: 'var(--accent)', color: '#fff' }}
            >
              {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
              {copied ? 'Copied' : 'Copy MCP URL'}
            </button>

            <button
              type="button"
              onClick={onToggleTheme}
              aria-label="Toggle theme"
              className="rounded-lg border p-1.5 transition hover:opacity-80 cursor-pointer"
              style={{
                backgroundColor: 'var(--bg-elevated)',
                borderColor: 'var(--border-subtle)',
                color: 'var(--text-secondary)',
              }}
            >
              {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
          </div>
        </header>

        <main className="flex-1 overflow-y-auto p-4 sm:p-6">
          <div className="mx-auto max-w-7xl space-y-5">{children}</div>
        </main>
      </div>
    </div>
  );
}

