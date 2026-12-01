import { ExternalLink, RefreshCw, ShieldAlert } from 'lucide-react';
import { MetricChart } from '../components/MetricChart';
import { apiRequest, formatBytes, formatCount, formatDuration, formatRate } from '../lib/api';
import type { DashboardState, NavTab, PermissionMode } from '../types/api';

interface OverviewViewProps {
  state: DashboardState;
  theme: 'dark' | 'light';
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
  onNavigate: (tab: NavTab) => void;
  onCopyUrl: (url: string) => void;
}

const MODES: Array<{ id: PermissionMode; title: string; desc: string; accent: string }> = [
  {
    id: 'yolo',
    title: 'YOLO (Direct)',
    desc: 'Immediate execution for files, PTY shells, and SSH. Server-side safety hooks stay active.',
    accent: '#ef4444',
  },
  {
    id: 'permission',
    title: 'Permission Queue',
    desc: 'Reads run immediately; writes, deletes, git mutations, and shell commands pause for review.',
    accent: '#f59e0b',
  },
  {
    id: 'readonly',
    title: 'Read-Only',
    desc: 'Inspection and search only. All mutating filesystem and shell actions are blocked.',
    accent: '#38bdf8',
  },
];

const AI_CONNECTORS = [
  { name: 'Gemini Apps', href: 'https://gemini.google.com/apps' },
  { name: 'Claude Connectors', href: 'https://claude.ai/settings/connectors' },
  { name: 'ChatGPT Connectors', href: 'https://chatgpt.com/#settings/Connectors' },
];

export function OverviewView({
  state,
  theme,
  onNotify,
  onRefresh,
  onNavigate,
  onCopyUrl,
}: OverviewViewProps) {
  const ts = state.timeseries.map((p) => p.ts);
  const cpuSeries = state.timeseries.map((p) => p.cpu_pct);
  const memSeries = state.timeseries.map((p) => p.mem_pct);
  const rxSeries = state.timeseries.map((p) => p.net_rx_kbps);
  const txSeries = state.timeseries.map((p) => p.net_tx_kbps);
  const callsSeries = state.timeseries.map((p) => p.calls_delta);
  const latSeries = state.timeseries.map((p) => p.avg_ms);
  const heapSeries = state.timeseries.map((p) => p.heap_mb);
  const goSeries = state.timeseries.map((p) => p.goroutines);

  async function switchMode(mode: PermissionMode) {
    try {
      await apiRequest('/api/mode', { mode });
      onNotify(`Execution mode switched to ${mode}`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Mode update failed', 'error');
    }
  }

  async function restartTunnel() {
    try {
      await apiRequest('/api/tunnel/restart', {});
      onNotify('Restarting Cloudflare tunnel...', 'info');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Tunnel restart failed', 'error');
    }
  }

  const primaryURL = state.mcp_url || state.connection_modes.local_mcp_url;

  const kpis = [
    {
      label: 'Service Uptime',
      value: formatDuration(state.stats.uptime_sec),
      sub: `Host ${formatDuration(state.host_info.uptime_sec)}`,
    },
    {
      label: 'MCP Calls',
      value: formatCount(state.stats.total_calls),
      sub: `Avg ${state.stats.avg_latency_ms} ms`,
    },
    {
      label: 'Error Rate',
      value: `${state.stats.error_rate_pct}%`,
      sub: `${state.stats.total_errors} err · ${state.stats.safety_blocks} safe`,
    },
    {
      label: 'Active Sessions',
      value: String(state.sessions),
      sub: `${state.clients.length} client(s) · ${state.connection_modes.sse_subscribers} UI`,
    },
    {
      label: 'Cache Hit Rate',
      value: `${state.cache.hit_rate}%`,
      sub: `${state.cache.files} files · ${formatBytes(state.cache.bytes_used)}`,
    },
    {
      label: 'Traffic I/O',
      value: formatBytes(state.stats.total_req_bytes + state.stats.total_resp_bytes),
      sub: state.stats.total_tokens ? `${formatCount(state.stats.total_tokens)} tok` : 'MCP payload',
    },
  ];

  return (
    <div className="space-y-5">
      {state.pending.length > 0 && (
        <div
          className="flex flex-wrap items-center justify-between gap-3 rounded-xl border px-4 py-3"
          style={{ backgroundColor: 'rgba(245,158,11,0.12)', borderColor: 'rgba(245,158,11,0.45)' }}
        >
          <div className="flex items-center gap-2.5 text-sm font-medium text-amber-300">
            <ShieldAlert className="h-5 w-5 shrink-0" />
            <span>{state.pending.length} mutating MCP request(s) awaiting your approval.</span>
          </div>
          <button
            type="button"
            onClick={() => onNavigate('approvals')}
            className="rounded-lg bg-amber-500 px-3 py-1.5 text-xs font-bold text-slate-950 hover:bg-amber-400 cursor-pointer"
          >
            Review Queue
          </button>
        </div>
      )}

      <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-6">
        {kpis.map((kpi) => (
          <div
            key={kpi.label}
            className="rounded-xl border p-3.5"
            style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
          >
            <div className="text-[11px] font-semibold uppercase tracking-wider" style={{ color: 'var(--text-muted)' }}>
              {kpi.label}
            </div>
            <div className="mt-1 text-xl font-bold tracking-tight tabular-nums">{kpi.value}</div>
            <div className="mt-0.5 truncate text-[11px]" style={{ color: 'var(--text-secondary)' }}>
              {kpi.sub}
            </div>
          </div>
        ))}
      </div>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            Execution & Permission Mode
          </h2>
          <span className="text-xs" style={{ color: 'var(--text-muted)' }}>
            Folder Jail: <strong>{state.settings.folder_jail ? 'Enforced' : 'Off'}</strong> · Safety Hooks:{' '}
            <strong>{state.settings.safety.enabled ? 'Active' : 'Paused'}</strong> · Workers:{' '}
            <strong>{state.settings.max_concurrency}</strong>
          </span>
        </div>
        <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
          {MODES.map((m) => {
            const active = state.settings.mode === m.id;
            return (
              <button
                key={m.id}
                type="button"
                onClick={() => void switchMode(m.id)}
                className="rounded-xl border-2 p-3.5 text-left transition cursor-pointer"
                style={{
                  backgroundColor: active ? `${m.accent}18` : 'var(--bg-elevated)',
                  borderColor: active ? m.accent : 'var(--border-subtle)',
                }}
              >
                <div className="text-sm font-semibold">{m.title}</div>
                <div className="mt-1 text-xs leading-relaxed" style={{ color: 'var(--text-secondary)' }}>
                  {m.desc}
                </div>
              </button>
            );
          })}
        </div>
      </section>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              MCP Connectivity & Transport Modes
            </h2>
            <div className="mt-0.5 text-xs" style={{ color: 'var(--text-muted)' }}>
              Cloudflare ({state.tunnel.mode}) · Status: <strong>{state.tunnel.status}</strong> · Restarts:{' '}
              {state.tunnel.restarts} · Loopback: <span className="font-mono-code">127.0.0.1:{state.connection_modes.port}</span>
              {state.connection_modes.lan_enabled ? ` · LAN: ${state.connection_modes.lan_url}` : ''}
              {state.connection_modes.stdio_enabled ? ' · Stdio Active' : ''}
            </div>
          </div>
          <button
            type="button"
            onClick={() => void restartTunnel()}
            className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium hover:opacity-85 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
          >
            <RefreshCw className="h-3.5 w-3.5" /> Restart Tunnel
          </button>
        </div>

        <div className="flex flex-wrap gap-2">
          <input
            readOnly
            value={primaryURL || 'Waiting for Cloudflare tunnel URL...'}
            className="font-mono-code min-w-[260px] flex-1 rounded-lg border px-3 py-2 text-xs"
            style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
          />
          {AI_CONNECTORS.map((c) => (
            <button
              key={c.name}
              type="button"
              onClick={() => {
                onCopyUrl(primaryURL);
                window.open(c.href, '_blank', 'noopener,noreferrer');
              }}
              className="flex items-center gap-1.5 rounded-lg border px-3 py-2 text-xs font-medium hover:opacity-85 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
            >
              {c.name} <ExternalLink className="h-3 w-3" />
            </button>
          ))}
        </div>
        {state.tunnel.error && (
          <div className="mt-2 text-xs text-red-400">Tunnel diagnostic: {state.tunnel.error}</div>
        )}
      </section>

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <MetricChart
          title="Host CPU & Memory Utilization"
          subtitle={`CPU ${state.host_info.cpu_pct}% · RAM ${state.host_info.mem_pct}%`}
          timestamps={ts}
          seriesData={[cpuSeries, memSeries]}
          seriesConfig={[
            { label: 'CPU', stroke: '#38bdf8', fill: 'rgba(56,189,248,0.12)', unit: '%' },
            { label: 'Memory', stroke: '#a855f7', fill: 'rgba(168,85,247,0.10)', unit: '%' },
          ]}
          yRange={[0, 100]}
          theme={theme}
        />
        <MetricChart
          title="Network Throughput"
          subtitle={`RX ${formatRate(state.host_info.net_rx_kbps)} · TX ${formatRate(state.host_info.net_tx_kbps)}`}
          timestamps={ts}
          seriesData={[rxSeries, txSeries]}
          seriesConfig={[
            { label: 'RX KB/s', stroke: '#22c55e', fill: 'rgba(34,197,94,0.10)', unit: ' KB/s' },
            { label: 'TX KB/s', stroke: '#f59e0b', fill: 'rgba(245,158,11,0.10)', unit: ' KB/s' },
          ]}
          theme={theme}
        />
        <MetricChart
          title="MCP Throughput & Avg Latency"
          subtitle={`${state.stats.total_calls} total · ${state.stats.avg_latency_ms} ms avg`}
          timestamps={ts}
          seriesData={[callsSeries, latSeries]}
          seriesConfig={[
            { label: 'Calls / 2s', stroke: '#38bdf8', unit: '' },
            { label: 'Avg ms', stroke: '#fb7185', unit: ' ms' },
          ]}
          theme={theme}
        />
        <MetricChart
          title="Go Runtime Heap & Goroutines"
          subtitle={`Heap ${state.runtime.heap_alloc_mb} MB · ${state.runtime.goroutines} goroutines`}
          timestamps={ts}
          seriesData={[heapSeries, goSeries]}
          seriesConfig={[
            { label: 'Heap MB', stroke: '#34d399', fill: 'rgba(52,211,153,0.10)', unit: ' MB' },
            { label: 'Goroutines', stroke: '#818cf8', unit: '' },
          ]}
          theme={theme}
        />
      </div>
    </div>
  );
}

