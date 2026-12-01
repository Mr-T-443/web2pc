import { useMemo, useState } from 'react';
import { ChevronDown, ChevronRight, Trash2 } from 'lucide-react';
import { apiRequest, formatBytes, prettyJSON, statusTone } from '../lib/api';
import type { DashboardState } from '../types/api';

interface ActivityViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
}

type FilterKind = 'all' | 'ok' | 'errors' | 'approval' | 'ssh' | 'cache';

export function ActivityView({ state, onNotify }: ActivityViewProps) {
  const [filter, setFilter] = useState<FilterKind>('all');
  const [query, setQuery] = useState('');
  const [openIds, setOpenIds] = useState<Set<string>>(new Set());

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return state.audit.filter((a) => {
      if (filter === 'ok' && a.status !== 'allowed' && a.status !== 'approved') return false;
      if (filter === 'errors' && (a.status === 'allowed' || a.status === 'approved' || a.status === 'running')) return false;
      if (filter === 'approval' && !['waiting_approval', 'approved', 'denied', 'blocked_safety'].includes(a.status)) return false;
      if (filter === 'ssh' && !a.ssh_profile && !a.ssh_target) return false;
      if (filter === 'cache' && !a.cache_hit) return false;
      if (q) {
        const hay = `${a.tool} ${a.target} ${a.status} ${a.decision ?? ''} ${a.error ?? ''} ${a.ssh_profile ?? ''} ${a.args}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [state.audit, filter, query]);

  function toggleOpen(id: string) {
    setOpenIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }

  async function clearHistory() {
    try {
      await apiRequest('/api/audit/clear', {});
      setOpenIds(new Set());
      onNotify('Execution history cleared', 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Clear failed', 'error');
    }
  }

  return (
    <div className="space-y-5">
      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
          MCP Tool Performance ({state.tools.length} Tools Registered)
        </h2>
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead>
              <tr className="border-b" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
                <th className="py-2 pr-3">Tool</th>
                <th className="py-2 pr-3">Category</th>
                <th className="py-2 pr-3 text-right">Calls</th>
                <th className="py-2 pr-3 text-right">Errors</th>
                <th className="py-2 pr-3 text-right">Avg</th>
                <th className="py-2 pr-3 text-right">P95</th>
                <th className="py-2 pr-3 text-right">Max</th>
                <th className="py-2 pr-3 text-right">Last</th>
                <th className="py-2 text-right">Payload</th>
              </tr>
            </thead>
            <tbody className="divide-y" style={{ borderColor: 'var(--border-subtle)' }}>
              {state.tools.map((t) => {
                const m = state.tool_metrics.find((x) => x.name === t.name);
                return (
                  <tr key={t.name}>
                    <td className="py-2.5 pr-3">
                      <div className="font-mono-code font-semibold">{t.name}</div>
                      <div className="text-[11px]" style={{ color: 'var(--text-muted)' }}>
                        {t.description}
                      </div>
                    </td>
                    <td className="py-2.5 pr-3 uppercase" style={{ color: 'var(--text-secondary)' }}>
                      {t.mode}
                    </td>
                    <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m?.calls ?? 0}</td>
                    <td
                      className="py-2.5 pr-3 text-right font-mono-code tabular-nums"
                      style={{ color: m?.errors ? 'var(--danger)' : undefined }}
                    >
                      {m?.errors ?? 0}
                    </td>
                    <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.avg_ms}ms` : '—'}</td>
                    <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.p95_ms}ms` : '—'}</td>
                    <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.max_ms}ms` : '—'}</td>
                    <td className="py-2.5 pr-3 text-right font-mono-code tabular-nums">{m ? `${m.last_ms}ms` : '—'}</td>
                    <td className="py-2.5 text-right font-mono-code tabular-nums">
                      {m ? formatBytes(m.total_bytes) : '—'}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </section>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-1.5">
            {(['all', 'ok', 'errors', 'approval', 'ssh', 'cache'] as FilterKind[]).map((f) => (
              <button
                key={f}
                type="button"
                onClick={() => setFilter(f)}
                className="rounded-lg border px-2.5 py-1 text-xs font-medium capitalize cursor-pointer"
                style={{
                  backgroundColor: filter === f ? 'var(--accent-strong)' : 'var(--bg-elevated)',
                  borderColor: filter === f ? 'var(--accent)' : 'var(--border-subtle)',
                  color: filter === f ? '#fff' : 'var(--text-secondary)',
                }}
              >
                {f}
              </button>
            ))}
            <span className="ml-1 font-mono-code text-xs tabular-nums" style={{ color: 'var(--text-muted)' }}>
              {filtered.length} / {state.audit.length}
            </span>
          </div>

          <div className="flex items-center gap-2">
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Search tool, target, error..."
              className="w-56 rounded-lg border px-3 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
            <button
              type="button"
              onClick={() => void clearHistory()}
              className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
            >
              <Trash2 className="h-3.5 w-3.5" /> Clear
            </button>
          </div>
        </div>

        <div className="space-y-1.5">
          {filtered.length === 0 ? (
            <div className="py-8 text-center text-sm" style={{ color: 'var(--text-muted)' }}>
              No matching MCP tool executions.
            </div>
          ) : (
            filtered.slice(0, 150).map((entry) => {
              const isOpen = openIds.has(entry.id);
              const tone = statusTone(entry.status);
              const badgeColor =
                tone === 'ok'
                  ? 'bg-emerald-500/15 text-emerald-400'
                  : tone === 'warn'
                    ? 'bg-amber-500/15 text-amber-300'
                    : tone === 'info'
                      ? 'bg-sky-500/15 text-sky-300'
                      : 'bg-red-500/15 text-red-400';

              return (
                <div
                  key={entry.id}
                  className="overflow-hidden rounded-lg border"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <button
                    type="button"
                    onClick={() => toggleOpen(entry.id)}
                    className="grid w-full grid-cols-[20px_68px_72px_115px_1fr_auto] items-center gap-2 px-3 py-2 text-left text-xs cursor-pointer"
                  >
                    {isOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                    <span className="font-mono-code tabular-nums" style={{ color: 'var(--text-muted)' }}>
                      {entry.ts}
                    </span>
                    <span className="font-mono-code font-semibold">{entry.tool}</span>
                    <span>
                      <span className={`rounded px-1.5 py-0.5 text-[10px] font-bold uppercase ${badgeColor}`}>
                        {entry.status}
                      </span>
                    </span>
                    <span className="truncate font-mono-code" style={{ color: 'var(--text-secondary)' }}>
                      {entry.ssh_profile ? `[ssh:${entry.ssh_profile}] ` : ''}
                      {entry.target || entry.error || entry.args}
                    </span>
                    <span className="font-mono-code text-right tabular-nums" style={{ color: 'var(--text-muted)' }}>
                      {entry.cache_hit ? 'HIT · ' : ''}
                      {entry.status === 'running' || entry.status === 'waiting_approval' ? '...' : `${entry.ms}ms`}
                    </span>
                  </button>

                  {isOpen && (
                    <div
                      className="space-y-2.5 border-t p-3 text-xs"
                      style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                    >
                      <div className="flex flex-wrap gap-x-4 gap-y-1" style={{ color: 'var(--text-secondary)' }}>
                        <span>Mode: <strong>{entry.mode}</strong></span>
                        {entry.decision && <span>Decision: <strong>{entry.decision}</strong></span>}
                        <span>Exec: <strong>{entry.exec_ms ?? 0}ms</strong></span>
                        <span>Gate Wait: <strong>{entry.gate_wait_ms ?? 0}ms</strong></span>
                        <span>
                          Payload: <strong>{formatBytes(entry.usage?.req_bytes ?? 0)}</strong> in /{' '}
                          <strong>{formatBytes(entry.usage?.resp_bytes ?? 0)}</strong> out
                        </span>
                        {entry.usage?.model && <span>Model: <strong>{entry.usage.model}</strong></span>}
                        {entry.usage?.total_tokens != null && (
                          <span>Tokens: <strong>{entry.usage.total_tokens}</strong></span>
                        )}
                        {entry.usage?.cost_usd != null && (
                          <span>Cost: <strong>${entry.usage.cost_usd.toFixed(4)}</strong></span>
                        )}
                        {entry.ssh_target && <span>SSH: <strong className="font-mono-code">{entry.ssh_target}</strong></span>}
                      </div>

                      {entry.error && (
                        <div className="rounded-lg border border-red-500/40 bg-red-500/10 p-2.5 text-red-300">
                          <strong>Error:</strong> {entry.error}
                          {entry.hint && <div className="mt-1 opacity-90">Hint: {entry.hint}</div>}
                        </div>
                      )}

                      <div>
                        <div className="mb-1 font-semibold" style={{ color: 'var(--text-muted)' }}>
                          Arguments
                        </div>
                        <pre
                          className="font-mono-code max-h-48 overflow-auto rounded border p-2 whitespace-pre-wrap break-words"
                          style={{ borderColor: 'var(--border-subtle)' }}
                        >
                          {prettyJSON(entry.args)}
                        </pre>
                      </div>

                      {entry.result && (
                        <div>
                          <div className="mb-1 font-semibold" style={{ color: 'var(--text-muted)' }}>
                            Result Preview
                          </div>
                          <pre
                            className="font-mono-code max-h-56 overflow-auto rounded border p-2 whitespace-pre-wrap break-words"
                            style={{ borderColor: 'var(--border-subtle)' }}
                          >
                            {entry.result}
                          </pre>
                        </div>
                      )}
                    </div>
                  )}
                </div>
              );
            })
          )}
        </div>
      </section>
    </div>
  );
}

