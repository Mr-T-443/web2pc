import { useState } from 'react';
import { Check, Shield, X } from 'lucide-react';
import { DiffViewer } from '../components/DiffViewer';
import { apiRequest } from '../lib/api';
import type { DashboardState, SafetyPolicy } from '../types/api';

interface ApprovalsViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

const SAFETY_TOGGLES: Array<{ key: keyof SafetyPolicy; label: string; desc: string }> = [
  { key: 'enabled', label: 'Master Safety Guardrails', desc: 'Enable server-side pre-execution policy hooks.' },
  { key: 'block_destructive', label: 'Block Destructive Commands', desc: 'Block rm -rf /, mkfs, dd to raw disks, fork bombs, and reverse shells.' },
  { key: 'block_system_paths', label: 'Protect System Paths', desc: 'Block writes to /etc, /boot, /usr, and Windows System32.' },
  { key: 'block_credentials', label: 'Protect Credentials & Secrets', desc: 'Block access to SSH private keys, .web2pc tokens, and cloud credentials.' },
  { key: 'escalate_high_risk', label: 'Escalate High-Risk Ops', desc: 'Require interactive approval for sudo, curl|sh, and .env reads.' },
  { key: 'strict_git', label: 'Strict Git Guardrails', desc: 'Block git -c injection and escalate force pushes or hard resets.' },
];

export function ApprovalsView({ state, onNotify, onRefresh }: ApprovalsViewProps) {
  const [reasons, setReasons] = useState<Record<string, string>>({});
  const pending = state.pending ?? [];
  const safetyEvents = state.safety_events ?? [];

  async function decide(id: string, approved: boolean) {
    try {
      await apiRequest(`/api/approvals/${encodeURIComponent(id)}`, {
        approved,
        reason: reasons[id]?.trim() || '',
      });
      setReasons((prev) => {
        const next = { ...prev };
        delete next[id];
        return next;
      });
      onNotify(approved ? 'Request approved' : 'Request denied', approved ? 'ok' : 'info');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Decision failed', 'error');
    }
  }

  async function toggleSafety(key: keyof SafetyPolicy, value: boolean) {
    try {
      const next: SafetyPolicy = { ...state.settings.safety, [key]: value };
      await apiRequest('/api/settings', { safety: next });
      onNotify('Safety policy updated', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Update failed', 'error');
    }
  }

  return (
    <div className="space-y-5">
      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex items-center justify-between">
          <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            Pending Approval Queue ({pending.length})
          </h2>
          <span className="font-mono-code text-xs" style={{ color: 'var(--text-muted)' }}>
            Timeout: {state.settings.approval_timeout_sec}s
          </span>
        </div>

        {pending.length === 0 ? (
          <div
            className="rounded-lg border border-dashed p-6 text-center text-sm"
            style={{ borderColor: 'var(--border-subtle)', color: 'var(--text-muted)' }}
          >
            No pending requests. Mutating calls in Permission Mode or safety escalations appear here in real time.
          </div>
        ) : (
          <div className="space-y-3">
            {pending.map((req) => (
              <div
                key={req.id}
                className="rounded-xl border p-4"
                style={{ backgroundColor: 'rgba(245,158,11,0.06)', borderColor: 'rgba(245,158,11,0.45)' }}
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="rounded bg-amber-500/20 px-2 py-0.5 font-mono-code text-xs font-bold text-amber-300">
                      {req.tool}
                    </span>
                    <span className="text-sm font-semibold">{req.summary}</span>
                  </div>
                  <span className="font-mono-code text-xs" style={{ color: 'var(--text-muted)' }}>
                    {new Date(req.created_at).toLocaleTimeString()}
                  </span>
                </div>

                {req.target && (
                  <div className="mt-1 font-mono-code text-xs" style={{ color: 'var(--text-secondary)' }}>
                    Target: {req.target}
                  </div>
                )}

                {req.preview && <DiffViewer content={req.preview} />}

                <div className="mt-3 flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    onClick={() => void decide(req.id, true)}
                    className="flex items-center gap-1.5 rounded-lg bg-emerald-600 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-emerald-500 cursor-pointer"
                  >
                    <Check className="h-3.5 w-3.5" /> Approve
                  </button>
                  <button
                    type="button"
                    onClick={() => void decide(req.id, false)}
                    className="flex items-center gap-1.5 rounded-lg bg-red-600 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-red-500 cursor-pointer"
                  >
                    <X className="h-3.5 w-3.5" /> Deny
                  </button>
                  <input
                    value={reasons[req.id] ?? ''}
                    onChange={(e) => setReasons((prev) => ({ ...prev, [req.id]: e.target.value }))}
                    placeholder="Optional denial reason..."
                    className="min-w-[200px] flex-1 rounded-lg border px-3 py-1.5 text-xs"
                    style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                  />
                </div>
              </div>
            ))}
          </div>
        )}
      </section>

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <div className="mb-3 flex items-center gap-2">
            <Shield className="h-4 w-4 text-sky-400" />
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Safety Guardrails Policy
            </h2>
          </div>
          <div className="divide-y" style={{ borderColor: 'var(--border-subtle)' }}>
            {SAFETY_TOGGLES.map((item) => (
              <label key={item.key} className="flex items-center justify-between gap-4 py-2.5 cursor-pointer">
                <div>
                  <div className="text-sm font-medium">{item.label}</div>
                  <div className="text-xs" style={{ color: 'var(--text-muted)' }}>
                    {item.desc}
                  </div>
                </div>
                <input
                  type="checkbox"
                  checked={state.settings.safety[item.key]}
                  onChange={(e) => void toggleSafety(item.key, e.target.checked)}
                  className="h-4 w-4 accent-sky-500"
                />
              </label>
            ))}
          </div>
        </section>

        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            Safety Interception Feed ({safetyEvents.length})
          </h2>
          {safetyEvents.length === 0 ? (
            <div className="text-sm" style={{ color: 'var(--text-muted)' }}>
              No safety interventions recorded.
            </div>
          ) : (
            <div className="max-h-80 space-y-2 overflow-y-auto">
              {safetyEvents.map((ev, i) => (
                <div
                  key={`${ev.ts}-${ev.rule_id}-${i}`}
                  className="rounded-lg border p-3 text-xs"
                  style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono-code font-bold text-red-400">
                      [{ev.action.toUpperCase()}] {ev.rule_id}
                    </span>
                    <span className="font-mono-code" style={{ color: 'var(--text-muted)' }}>
                      {ev.ts}
                    </span>
                  </div>
                  <div className="mt-1 font-medium">
                    {ev.tool} — {ev.reason}
                  </div>
                  <div className="mt-0.5 truncate font-mono-code" style={{ color: 'var(--text-muted)' }}>
                    {ev.target}
                  </div>
                </div>
              ))}
            </div>
          )}
        </section>
      </div>
    </div>
  );
}

