import { useMemo, useState } from 'react';
import { Download, Trash2 } from 'lucide-react';
import { apiRequest } from '../lib/api';
import type { DashboardState, LogLevel } from '../types/api';

interface LogsViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

const LEVELS: LogLevel[] = ['trace', 'debug', 'info', 'warn', 'error'];

const LEVEL_STYLES: Record<LogLevel, string> = {
  trace: 'bg-slate-500/20 text-slate-300',
  debug: 'bg-cyan-500/20 text-cyan-300',
  info: 'bg-emerald-500/20 text-emerald-400',
  warn: 'bg-amber-500/20 text-amber-300',
  error: 'bg-red-500/20 text-red-400',
};

export function LogsView({ state, onNotify, onRefresh }: LogsViewProps) {
  const [levelFilter, setLevelFilter] = useState<string>('all');
  const [compFilter, setCompFilter] = useState<string>('all');
  const [query, setQuery] = useState('');

  const components = useMemo(() => {
    const set = new Set<string>();
    for (const l of state.logs) set.add(l.component);
    return Array.from(set).sort();
  }, [state.logs]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return state.logs.filter((l) => {
      if (levelFilter !== 'all' && l.level !== levelFilter) return false;
      if (compFilter !== 'all' && l.component !== compFilter) return false;
      if (q && !`${l.component} ${l.level} ${l.message}`.toLowerCase().includes(q)) return false;
      return true;
    });
  }, [state.logs, levelFilter, compFilter, query]);

  async function changeServerLevel(level: LogLevel) {
    try {
      await apiRequest('/api/settings', { log_level: level });
      onNotify(`Server log level set to ${level}`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to update log level', 'error');
    }
  }

  async function clearLogs() {
    try {
      await apiRequest('/api/logs/clear', {});
      onNotify('Diagnostic log buffer cleared', 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to clear logs', 'error');
    }
  }

  function exportLogs() {
    const text = filtered
      .map((l) => `${l.ts} [${l.level.toUpperCase()}] [${l.component}] ${l.message}`)
      .join('\n');
    const blob = new Blob([text], { type: 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `web2pc-diagnostics-${new Date().toISOString().slice(0, 19).replace(/:/g, '-')}.log`;
    a.click();
    URL.revokeObjectURL(url);
  }

  return (
    <section
      className="rounded-xl border p-4"
      style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
    >
      <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            Live Diagnostic Logs ({filtered.length} / {state.logs.length})
          </h2>
          <p className="mt-0.5 text-xs" style={{ color: 'var(--text-muted)' }}>
            Real-time ring buffer across MCP, HTTP, Cache, Tunnel, Safety, Gate, and SSH subsystems.
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <label className="flex items-center gap-1.5 text-xs" style={{ color: 'var(--text-secondary)' }}>
            Server Level
            <select
              value={state.settings.log_level}
              onChange={(e) => void changeServerLevel(e.target.value as LogLevel)}
              className="rounded-lg border px-2 py-1 font-mono-code text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            >
              {LEVELS.map((lv) => (
                <option key={lv} value={lv}>
                  {lv}
                </option>
              ))}
            </select>
          </label>

          <button
            type="button"
            onClick={exportLogs}
            className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
          >
            <Download className="h-3.5 w-3.5" /> Export
          </button>

          <button
            type="button"
            onClick={() => void clearLogs()}
            className="flex items-center gap-1 rounded-lg border px-2.5 py-1.5 text-xs hover:opacity-85 cursor-pointer"
            style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
          >
            <Trash2 className="h-3.5 w-3.5" /> Clear
          </button>
        </div>
      </div>

      <div className="mb-3 flex flex-wrap items-center gap-2">
        <select
          value={levelFilter}
          onChange={(e) => setLevelFilter(e.target.value)}
          className="rounded-lg border px-2.5 py-1.5 text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        >
          <option value="all">All Levels</option>
          {LEVELS.map((lv) => (
            <option key={lv} value={lv}>
              {lv.toUpperCase()}
            </option>
          ))}
        </select>

        <select
          value={compFilter}
          onChange={(e) => setCompFilter(e.target.value)}
          className="rounded-lg border px-2.5 py-1.5 text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        >
          <option value="all">All Components</option>
          {components.map((c) => (
            <option key={c} value={c}>
              {c}
            </option>
          ))}
        </select>

        <input
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder="Filter messages..."
          className="min-w-[200px] flex-1 rounded-lg border px-3 py-1.5 text-xs"
          style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
        />
      </div>

      <div
        className="font-mono-code max-h-[560px] overflow-auto rounded-lg border p-2 text-xs"
        style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
      >
        {filtered.length === 0 ? (
          <div className="py-8 text-center font-sans text-sm" style={{ color: 'var(--text-muted)' }}>
            No log entries match the active filters.
          </div>
        ) : (
          filtered.slice(0, 400).map((l, i) => (
            <div
              key={`${l.ts}-${l.component}-${i}`}
              className="grid grid-cols-[84px_54px_56px_1fr] items-start gap-2 border-b py-1 last:border-b-0"
              style={{ borderColor: 'var(--border-subtle)' }}
            >
              <span className="tabular-nums" style={{ color: 'var(--text-muted)' }}>
                {l.ts}
              </span>
              <span>
                <span className={`rounded px-1.5 py-0.5 text-[10px] font-bold uppercase ${LEVEL_STYLES[l.level] ?? ''}`}>
                  {l.level}
                </span>
              </span>
              <span className="font-semibold text-sky-400">{l.component}</span>
              <span className="break-words whitespace-pre-wrap">{l.message}</span>
            </div>
          ))
        )}
      </div>
    </section>
  );
}

