import { RefreshCw, Trash2 } from 'lucide-react';
import { apiRequest, formatBytes, formatCount, formatDuration, formatRate } from '../lib/api';
import type { DashboardState } from '../types/api';

interface SystemViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

function ProgressBar({ pct, color }: { pct: number; color: string }) {
  const clamped = Math.max(0, Math.min(100, pct));
  return (
    <div className="h-2 w-full overflow-hidden rounded-full" style={{ backgroundColor: 'var(--bg-input)' }}>
      <div className="h-full rounded-full transition-all" style={{ width: `${clamped}%`, backgroundColor: color }} />
    </div>
  );
}

export function SystemView({ state, onNotify, onRefresh }: SystemViewProps) {
  const h = state.host_info;
  const rt = state.runtime;
  const c = state.cache;
  const cm = state.connection_modes;
  const cachePct = c.bytes_cap > 0 ? Math.round((c.bytes_used / c.bytes_cap) * 100) : 0;

  async function refreshCache() {
    try {
      await apiRequest('/api/cache/refresh', {});
      onNotify('Workspace cache refreshed', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Cache refresh failed', 'error');
    }
  }

  async function clearCache() {
    try {
      await apiRequest('/api/cache/clear', {});
      onNotify('Workspace cache cleared', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Cache clear failed', 'error');
    }
  }

  return (
    <div className="space-y-5">
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            Host Machine & Compute
          </h2>
          <dl className="grid grid-cols-2 gap-x-4 gap-y-2.5 text-xs">
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Hostname</dt>
              <dd className="font-mono-code font-medium">{h.static.hostname || '—'}</dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>OS / Distro</dt>
              <dd className="font-medium">
                {h.static.platform ? `${h.static.platform} ${h.static.platform_version ?? ''}` : h.static.os}
              </dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Kernel</dt>
              <dd className="font-mono-code">{h.static.kernel || '—'}</dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Architecture</dt>
              <dd className="font-mono-code">{h.static.arch}</dd>
            </div>
            <div className="col-span-2">
              <dt style={{ color: 'var(--text-muted)' }}>Processor</dt>
              <dd className="font-medium">
                {h.static.cpu_model || h.static.arch} ({h.static.cores}c / {h.static.threads}t)
              </dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Load Average (1 / 5 / 15m)</dt>
              <dd className="font-mono-code tabular-nums">
                {h.load_1} / {h.load_5} / {h.load_15}
              </dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Host Uptime</dt>
              <dd className="font-mono-code tabular-nums">{formatDuration(h.uptime_sec)}</dd>
            </div>
          </dl>

          <div className="mt-4 space-y-3">
            <div>
              <div className="mb-1 flex justify-between text-xs">
                <span>CPU Usage</span>
                <span className="font-mono-code tabular-nums">{h.cpu_pct}%</span>
              </div>
              <ProgressBar pct={h.cpu_pct} color="#38bdf8" />
            </div>
            <div>
              <div className="mb-1 flex justify-between text-xs">
                <span>
                  Memory ({h.mem_used_mb} / {h.mem_total_mb} MB · {h.mem_avail_mb} MB avail)
                </span>
                <span className="font-mono-code tabular-nums">{h.mem_pct}%</span>
              </div>
              <ProgressBar pct={h.mem_pct} color="#a855f7" />
            </div>
            {h.swap_total_mb > 0 && (
              <div>
                <div className="mb-1 flex justify-between text-xs">
                  <span>
                    Swap ({h.swap_used_mb} / {h.swap_total_mb} MB)
                  </span>
                  <span className="font-mono-code tabular-nums">{h.swap_pct}%</span>
                </div>
                <ProgressBar pct={h.swap_pct} color="#f59e0b" />
              </div>
            )}
          </div>
        </section>

        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="mb-3 flex items-center justify-between">
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Go Runtime & Workspace LRU Cache
            </h2>
            <div className="flex gap-1.5">
              <button
                type="button"
                onClick={() => void refreshCache()}
                className="flex items-center gap-1 rounded border px-2 py-1 text-xs hover:opacity-85 cursor-pointer"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
              >
                <RefreshCw className="h-3 w-3" /> Refresh
              </button>
              <button
                type="button"
                onClick={() => void clearCache()}
                className="flex items-center gap-1 rounded border px-2 py-1 text-xs hover:opacity-85 cursor-pointer"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
              >
                <Trash2 className="h-3 w-3" /> Clear
              </button>
            </div>
          </div>

          <dl className="grid grid-cols-3 gap-3 text-xs">
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Go Runtime</dt>
              <dd className="font-mono-code">{rt.go_version}</dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Heap / Sys</dt>
              <dd className="font-mono-code tabular-nums">
                {rt.heap_alloc_mb} / {rt.sys_mb} MB
              </dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Goroutines / Objs</dt>
              <dd className="font-mono-code tabular-nums">
                {rt.goroutines} / {formatCount(rt.heap_objects)}
              </dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>GC Cycles</dt>
              <dd className="font-mono-code tabular-nums">
                {rt.num_gc} ({rt.last_gc_pause_ms} ms)
              </dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Watcher</dt>
              <dd className="font-mono-code">{c.watcher_active ? 'fsnotify active' : 'inactive'}</dd>
            </div>
            <div>
              <dt style={{ color: 'var(--text-muted)' }}>Hit / Miss Latency</dt>
              <dd className="font-mono-code tabular-nums">
                {c.avg_hit_us}µs / {c.avg_miss_us}µs
              </dd>
            </div>
          </dl>

          <div className="mt-4">
            <div className="mb-1 flex justify-between text-xs">
              <span>
                LRU Cache ({formatBytes(c.bytes_used)} / {formatBytes(c.bytes_cap)} · {c.files} files · {c.dirs} dirs)
              </span>
              <span className="font-mono-code tabular-nums">
                {c.hit_rate}% hit ({c.hits}/{c.hits + c.misses})
              </span>
            </div>
            <ProgressBar pct={cachePct} color="#22c55e" />
            <div className="mt-1.5 flex justify-between text-[11px]" style={{ color: 'var(--text-muted)' }}>
              <span>Auto invalidations: {c.auto_invalidations}</span>
              <span>Evictions: {c.evictions} · Refreshes: {c.manual_refreshes}</span>
            </div>
          </div>

          {c.hot_files && c.hot_files.length > 0 && (
            <div className="mt-4">
              <div className="mb-1.5 text-[11px] font-semibold uppercase" style={{ color: 'var(--text-muted)' }}>
                Hot Cached Files
              </div>
              <div className="max-h-32 space-y-1 overflow-y-auto text-xs">
                {c.hot_files.slice(0, 6).map((f) => (
                  <div key={f.path} className="flex justify-between gap-2 font-mono-code">
                    <span className="truncate">{f.path}</span>
                    <span className="shrink-0 tabular-nums" style={{ color: 'var(--text-muted)' }}>
                      {f.hits} hits · {formatBytes(f.bytes)}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          )}
        </section>
      </div>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
          Service Transports & Availability
        </h2>
        <dl className="grid grid-cols-2 gap-3 text-xs sm:grid-cols-4">
          <div>
            <dt style={{ color: 'var(--text-muted)' }}>Loopback Dashboard</dt>
            <dd className="font-mono-code">{cm.loopback_url}</dd>
          </div>
          <div>
            <dt style={{ color: 'var(--text-muted)' }}>LAN Access</dt>
            <dd className="font-mono-code">{cm.lan_enabled ? cm.lan_url || 'Enabled' : 'Loopback Only'}</dd>
          </div>
          <div>
            <dt style={{ color: 'var(--text-muted)' }}>Stdio MCP</dt>
            <dd className="font-mono-code">{cm.stdio_enabled ? 'Active' : 'Disabled'}</dd>
          </div>
          <div>
            <dt style={{ color: 'var(--text-muted)' }}>Cloudflare Tunnel</dt>
            <dd className="font-mono-code">
              {cm.tunnel_mode} · {cm.tunnel_status}
            </dd>
          </div>
        </dl>
      </section>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
          Storage Volumes
        </h2>
        {(h.disks ?? []).length === 0 ? (
          <div className="text-sm" style={{ color: 'var(--text-muted)' }}>
            No physical volumes reported.
          </div>
        ) : (
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2 lg:grid-cols-3">
            {(h.disks ?? []).map((d) => (
              <div
                key={d.mount}
                className="rounded-lg border p-3 text-xs"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate font-mono-code font-semibold">{d.mount}</span>
                  <span
                    className="shrink-0 rounded px-1.5 py-0.5 text-[10px] font-semibold"
                    style={{ backgroundColor: 'var(--bg-input)', color: 'var(--text-secondary)' }}
                  >
                    {[d.fs_type, d.kind].filter(Boolean).join(' · ') || 'disk'}
                  </span>
                </div>
                <div className="mt-2 mb-1 flex justify-between tabular-nums" style={{ color: 'var(--text-secondary)' }}>
                  <span>
                    {d.used_gb} / {d.total_gb} GB used ({d.free_gb} GB free)
                  </span>
                  <span className="font-mono-code">{d.used_pct}%</span>
                </div>
                <ProgressBar pct={d.used_pct} color={d.used_pct > 85 ? '#ef4444' : '#38bdf8'} />
              </div>
            ))}
          </div>
        )}
      </section>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
          Network Interfaces
        </h2>
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead>
              <tr className="border-b" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
                <th className="py-2 pr-3">Interface</th>
                <th className="py-2 pr-3">Status</th>
                <th className="py-2 pr-3">Stack</th>
                <th className="py-2 pr-3 text-right">RX Rate</th>
                <th className="py-2 pr-3 text-right">TX Rate</th>
                <th className="py-2 pr-3 text-right">Total RX / TX</th>
                <th className="py-2 pr-3 text-right">Packets (R / S)</th>
                <th className="py-2 text-right">Errors (In / Out)</th>
              </tr>
            </thead>
            <tbody className="divide-y" style={{ borderColor: 'var(--border-subtle)' }}>
              {(h.nets ?? []).map((n) => (
                <tr key={n.name}>
                  <td className="py-2 pr-3 font-mono-code font-semibold">{n.name}</td>
                  <td className="py-2 pr-3">
                    <span className={n.up ? 'text-emerald-400' : 'text-red-400'}>{n.up ? 'UP' : 'DOWN'}</span>
                  </td>
                  <td className="py-2 pr-3 font-mono-code">
                    {[n.ipv4 && 'IPv4', n.ipv6 && 'IPv6'].filter(Boolean).join(' / ')}
                  </td>
                  <td className="py-2 pr-3 text-right font-mono-code tabular-nums text-emerald-400">
                    {formatRate(n.rx_kbps)}
                  </td>
                  <td className="py-2 pr-3 text-right font-mono-code tabular-nums text-amber-400">
                    {formatRate(n.tx_kbps)}
                  </td>
                  <td className="py-2 pr-3 text-right font-mono-code tabular-nums">
                    {formatBytes(n.rx_bytes)} / {formatBytes(n.tx_bytes)}
                  </td>
                  <td className="py-2 pr-3 text-right font-mono-code tabular-nums">
                    {formatCount(n.packets_recv)} / {formatCount(n.packets_sent)}
                  </td>
                  <td className="py-2 text-right font-mono-code tabular-nums">
                    {n.err_in} / {n.err_out}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
    </div>
  );
}

