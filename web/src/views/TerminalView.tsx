import { useEffect, useRef, useState } from 'react';
import { Play, Plug, Square, Terminal as TermIcon } from 'lucide-react';
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import '@xterm/xterm/css/xterm.css';
import { apiRequest, getAdminSecret, statusTone } from '../lib/api';
import type { DashboardState, ExecSession } from '../types/api';

interface TerminalViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

export function TerminalView({ state, onNotify, onRefresh }: TerminalViewProps) {
  const [attachedId, setAttachedId] = useState<string>('');
  const [selectedProfile, setSelectedProfile] = useState<string>('');
  const termHostRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const el = termHostRef.current;
    if (!el || !attachedId) return;

    const term = new Terminal({
      cursorBlink: true,
      fontSize: 13,
      lineHeight: 1.15,
      scrollback: 5000,
      fontFamily: '"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace',
      theme: {
        background: '#090b10',
        foreground: '#e2e8f0',
        cursor: '#38bdf8',
      },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(el);

    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsUrl = `${proto}//${window.location.host}/api/ws/terminal?admin=${encodeURIComponent(getAdminSecret())}&id=${encodeURIComponent(attachedId)}`;
    const ws = new WebSocket(wsUrl);
    ws.binaryType = 'arraybuffer';

    const syncSize = () => {
      if (el.clientWidth < 40 || el.clientHeight < 40) return;
      fit.fit();
      term.refresh(0, Math.max(0, term.rows - 1));
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }));
      }
    };

    ws.onopen = () => {
      syncSize();
      term.focus();
    };
    ws.onmessage = (ev) => {
      if (ev.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(ev.data));
      } else {
        term.write(String(ev.data));
      }
    };
    ws.onclose = () => {
      term.write('\r\n\x1b[90m[session disconnected]\x1b[0m\r\n');
    };

    const onData = term.onData((data) => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: 'input', data }));
      }
    });

    let rafId = 0;
    const ro = new ResizeObserver(() => {
      cancelAnimationFrame(rafId);
      rafId = requestAnimationFrame(syncSize);
    });
    ro.observe(el);
    rafId = requestAnimationFrame(syncSize);
    void document.fonts?.ready.then(() => {
      term.clearTextureAtlas();
      syncSize();
    });

    return () => {
      cancelAnimationFrame(rafId);
      ro.disconnect();
      onData.dispose();
      ws.close();
      term.dispose();
    };
  }, [attachedId]);

  async function launchSession(target: 'local' | 'ssh') {
    try {
      const res = await apiRequest<{ session: ExecSession }>('/api/sessions/start', {
        target,
        profile: target === 'ssh' ? selectedProfile : '',
        cols: 110,
        rows: 32,
      });
      setAttachedId(res.session.id);
      onNotify(`Started ${res.session.kind} session ${res.session.id}`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to start terminal', 'error');
    }
  }

  async function killSession(id: string) {
    try {
      await apiRequest('/api/sessions/kill', { id });
      if (attachedId === id) setAttachedId('');
      onNotify(`Stopped session ${id}`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Kill failed', 'error');
    }
  }

  return (
    <div className="space-y-5">
      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
          Connected MCP Clients ({state.clients.length})
        </h2>
        {state.clients.length === 0 ? (
          <div className="text-sm" style={{ color: 'var(--text-muted)' }}>
            No MCP clients have connected yet.
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead>
                <tr className="border-b" style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}>
                  <th className="py-2 pr-3">Client</th>
                  <th className="py-2 pr-3">Protocol</th>
                  <th className="py-2 pr-3">Transport</th>
                  <th className="py-2 pr-3">Remote</th>
                  <th className="py-2 pr-3 text-right">Requests</th>
                  <th className="py-2 text-right">Last Seen</th>
                </tr>
              </thead>
              <tbody className="divide-y" style={{ borderColor: 'var(--border-subtle)' }}>
                {state.clients.map((c) => (
                  <tr key={c.id}>
                    <td className="py-2 pr-3 font-medium">
                      {c.name || 'mcp-client'}{' '}
                      {c.version && <span style={{ color: 'var(--text-muted)' }}>v{c.version}</span>}
                    </td>
                    <td className="py-2 pr-3 font-mono-code">{c.protocol || '—'}</td>
                    <td className="py-2 pr-3 font-mono-code">{c.transport}</td>
                    <td className="py-2 pr-3 font-mono-code">{c.remote}</td>
                    <td className="py-2 pr-3 text-right font-mono-code tabular-nums">{c.requests}</td>
                    <td className="py-2 text-right font-mono-code tabular-nums" style={{ color: 'var(--text-muted)' }}>
                      {new Date(c.last_seen).toLocaleTimeString()}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <TermIcon className="h-4 w-4 text-sky-400" />
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Interactive PTY / SSH Terminal & Background Tasks ({state.execs.length})
            </h2>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              onClick={() => void launchSession('local')}
              className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 cursor-pointer"
            >
              <Play className="h-3.5 w-3.5" /> Local Shell
            </button>
            {(state.settings.ssh_profiles?.length ?? 0) > 0 && (
              <>
                <select
                  value={selectedProfile}
                  onChange={(e) => setSelectedProfile(e.target.value)}
                  className="rounded-lg border px-2.5 py-1.5 text-xs"
                  style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                >
                  <option value="">Select SSH Profile...</option>
                  {(state.settings.ssh_profiles ?? []).map((p) => (
                    <option key={p.name} value={p.name}>
                      {p.name} ({p.user}@{p.host})
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  disabled={!selectedProfile}
                  onClick={() => void launchSession('ssh')}
                  className="rounded-lg border px-3 py-1.5 text-xs font-semibold disabled:opacity-40 hover:opacity-85 cursor-pointer"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
                >
                  Open SSH
                </button>
              </>
            )}
          </div>
        </div>

        <div className="mb-3 space-y-1.5">
          {state.execs.length === 0 ? (
            <div className="text-xs" style={{ color: 'var(--text-muted)' }}>
              No active or recent PTY/SSH sessions. Start a local shell or attach to any AI-launched session.
            </div>
          ) : (
            state.execs.map((s) => {
              const tone = statusTone(s.status);
              const badge =
                tone === 'info'
                  ? 'bg-sky-500/15 text-sky-300'
                  : tone === 'ok'
                    ? 'bg-emerald-500/15 text-emerald-400'
                    : 'bg-red-500/15 text-red-400';

              return (
                <div
                  key={s.id}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs"
                  style={{
                    backgroundColor: attachedId === s.id ? 'rgba(56,189,248,0.12)' : 'var(--bg-elevated)',
                    borderColor: attachedId === s.id ? 'var(--accent)' : 'var(--border-subtle)',
                  }}
                >
                  <div className="flex min-w-0 items-center gap-2">
                    <span className="font-mono-code font-bold uppercase text-sky-400">{s.kind}</span>
                    <span className="font-mono-code font-semibold">{s.id}</span>
                    <span className={`rounded px-1.5 py-0.5 text-[10px] font-bold uppercase ${badge}`}>
                      {s.status}
                      {s.exit_code !== undefined ? ` (${s.exit_code})` : ''}
                    </span>
                    <span className="truncate font-mono-code" style={{ color: 'var(--text-secondary)' }}>
                      {s.command}
                    </span>
                  </div>

                  <div className="flex items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => setAttachedId(attachedId === s.id ? '' : s.id)}
                      className="flex items-center gap-1 rounded border px-2.5 py-1 text-xs font-medium cursor-pointer"
                      style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-strong)' }}
                    >
                      <Plug className="h-3 w-3" /> {attachedId === s.id ? 'Detach' : 'Attach'}
                    </button>
                    {s.status === 'running' && (
                      <button
                        type="button"
                        onClick={() => void killSession(s.id)}
                        className="flex items-center gap-1 rounded bg-red-600/85 px-2.5 py-1 text-xs font-medium text-white hover:bg-red-500 cursor-pointer"
                      >
                        <Square className="h-3 w-3" /> Kill
                      </button>
                    )}
                  </div>
                </div>
              );
            })
          )}
        </div>

        <div
          className="overflow-hidden rounded-xl border p-3"
          style={{ backgroundColor: '#090b10', borderColor: 'var(--border-subtle)' }}
        >
          {attachedId ? (
            <div ref={termHostRef} className="relative h-[440px] w-full overflow-hidden" />
          ) : (
            <div className="flex h-48 items-center justify-center text-xs" style={{ color: 'var(--text-muted)' }}>
              Launch or attach to a session above to open the live WebSocket terminal.
            </div>
          )}
        </div>
      </section>
    </div>
  );
}

