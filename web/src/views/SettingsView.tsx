import { useEffect, useState } from 'react';
import { FolderOpen, KeyRound, Plus, Save, ShieldCheck, Trash2, Zap } from 'lucide-react';
import { apiRequest, formatBytes } from '../lib/api';
import type { DashboardState, SSHProfile, SSHTestResult } from '../types/api';

interface SettingsViewProps {
  state: DashboardState;
  onNotify: (msg: string, tone?: 'info' | 'ok' | 'error') => void;
  onRefresh: () => void;
}

interface SSHFormState {
  name: string;
  host: string;
  port: string;
  user: string;
  key_path: string;
  passphrase: string;
  password: string;
  clear_passphrase: boolean;
  clear_password: boolean;
  insecure_host_key: boolean;
  description: string;
  editingExisting: boolean;
  has_passphrase: boolean;
  has_password: boolean;
}

const EMPTY_SSH_FORM: SSHFormState = {
  name: '',
  host: '',
  port: '22',
  user: 'root',
  key_path: '',
  passphrase: '',
  password: '',
  clear_passphrase: false,
  clear_password: false,
  insecure_host_key: false,
  description: '',
  editingExisting: false,
  has_passphrase: false,
  has_password: false,
};

export function SettingsView({ state, onNotify, onRefresh }: SettingsViewProps) {
  const [projectPath, setProjectPath] = useState(state.settings.project_root);
  const [picking, setPicking] = useState(false);

  const [approvalSec, setApprovalSec] = useState(String(state.settings.approval_timeout_sec));
  const [maxConc, setMaxConc] = useState(String(state.settings.max_concurrency));
  const [maxOut, setMaxOut] = useState(String(state.settings.max_output_chars));

  const [instrFile, setInstrFile] = useState(state.settings.system_instructions_file ?? '');
  const [instrText, setInstrText] = useState(state.settings.system_instructions_text ?? '');

  const [sshForm, setSSHForm] = useState<SSHFormState>(EMPTY_SSH_FORM);
  const [sshDiag, setSSHDiag] = useState<SSHTestResult | null>(null);
  const [sshBusy, setSSHBusy] = useState<string>('');

  useEffect(() => {
    setProjectPath(state.settings.project_root);
  }, [state.settings.project_root]);

  useEffect(() => {
    setApprovalSec(String(state.settings.approval_timeout_sec));
    setMaxConc(String(state.settings.max_concurrency));
    setMaxOut(String(state.settings.max_output_chars));
  }, [state.settings.approval_timeout_sec, state.settings.max_concurrency, state.settings.max_output_chars]);

  useEffect(() => {
    setInstrFile(state.settings.system_instructions_file ?? '');
    setInstrText(state.settings.system_instructions_text ?? '');
  }, [state.settings.system_instructions_file, state.settings.system_instructions_text]);

  async function saveProject(targetPath: string) {
    const trimmed = targetPath.trim();
    if (!trimmed) return;
    try {
      await apiRequest('/api/project', { path: trimmed });
      onNotify(`Workspace switched to ${trimmed}`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Workspace switch failed', 'error');
    }
  }

  async function browseFolder() {
    setPicking(true);
    try {
      const res = await apiRequest<{ status: string; error?: string }>('/api/pick-folder', {});
      if (res.status === 'ok') {
        onNotify('Workspace updated', 'ok');
        onRefresh();
      } else if (res.error) {
        onNotify(res.error, 'info');
      }
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Folder picker failed', 'error');
    } finally {
      setPicking(false);
    }
  }

  async function toggleJail(enabled: boolean) {
    try {
      await apiRequest('/api/settings', { folder_jail: enabled });
      onNotify(`Folder jail ${enabled ? 'enabled' : 'disabled'}`, 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Update failed', 'error');
    }
  }

  async function saveRuntimeLimits() {
    try {
      await apiRequest('/api/settings', {
        approval_timeout_sec: Number(approvalSec),
        max_concurrency: Number(maxConc),
        max_output_chars: Number(maxOut),
      });
      onNotify('Runtime limits saved', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Invalid runtime limits', 'error');
    }
  }

  async function saveInstructions() {
    try {
      await apiRequest('/api/instructions', { file: instrFile.trim(), text: instrText });
      onNotify('System instructions saved', 'ok');
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to save instructions', 'error');
    }
  }

  function loadProfileIntoForm(p: SSHProfile) {
    setSSHForm({
      name: p.name,
      host: p.host,
      port: String(p.port ?? 22),
      user: p.user ?? 'root',
      key_path: p.key_path ?? '',
      passphrase: '',
      password: '',
      clear_passphrase: false,
      clear_password: false,
      insecure_host_key: Boolean(p.insecure_host_key),
      description: p.description ?? '',
      editingExisting: true,
      has_passphrase: Boolean(p.has_passphrase),
      has_password: Boolean(p.has_password),
    });
  }

  async function saveSSHProfile() {
    try {
      const payload: Record<string, unknown> = {
        name: sshForm.name.trim(),
        host: sshForm.host.trim(),
        port: Number(sshForm.port) || 22,
        user: sshForm.user.trim() || 'root',
        key_path: sshForm.key_path.trim(),
        insecure_host_key: sshForm.insecure_host_key,
        description: sshForm.description.trim(),
        clear_passphrase: sshForm.clear_passphrase,
        clear_password: sshForm.clear_password,
      };
      if (sshForm.passphrase) payload.passphrase = sshForm.passphrase;
      if (sshForm.password) payload.password = sshForm.password;

      await apiRequest('/api/ssh/profiles', payload);
      onNotify(`Saved SSH profile "${sshForm.name.trim()}"`, 'ok');
      setSSHForm(EMPTY_SSH_FORM);
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Failed to save SSH profile', 'error');
    }
  }

  async function deleteSSHProfile(name: string) {
    try {
      await apiRequest(`/api/ssh/profiles/${encodeURIComponent(name)}`, undefined, 'DELETE');
      onNotify(`Deleted SSH profile "${name}"`, 'ok');
      if (sshForm.name === name) setSSHForm(EMPTY_SSH_FORM);
      onRefresh();
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Delete failed', 'error');
    }
  }

  async function testSSHProfile(name: string) {
    setSSHBusy(`test:${name}`);
    try {
      const res = await apiRequest<SSHTestResult>('/api/ssh/test', { profile: name });
      setSSHDiag(res);
      onNotify(res.ok ? `SSH ${name} OK (${res.dial_ms}ms)` : `SSH ${name} failed`, res.ok ? 'ok' : 'error');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'SSH test failed', 'error');
    } finally {
      setSSHBusy('');
    }
  }

  async function trustSSHHost(name: string) {
    setSSHBusy(`trust:${name}`);
    try {
      const res = await apiRequest<SSHTestResult>('/api/ssh/trust', { profile: name });
      setSSHDiag(res);
      onNotify(`Pinned host key for "${name}"`, 'ok');
    } catch (err) {
      onNotify(err instanceof Error ? err.message : 'Host key trust failed', 'error');
    } finally {
      setSSHBusy('');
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
            Workspace & Folder Jail
          </h2>
          <div className="flex flex-wrap gap-2">
            <input
              value={projectPath}
              onChange={(e) => setProjectPath(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter') void saveProject(projectPath);
              }}
              className="font-mono-code min-w-[200px] flex-1 rounded-lg border px-3 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
            <button
              type="button"
              onClick={() => void saveProject(projectPath)}
              className="rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 cursor-pointer"
            >
              Switch
            </button>
            <button
              type="button"
              disabled={picking}
              onClick={() => void browseFolder()}
              className="flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium disabled:opacity-50 cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-strong)' }}
            >
              <FolderOpen className="h-3.5 w-3.5" /> {picking ? 'Picking...' : 'Browse'}
            </button>
          </div>

          {state.settings.recent_projects.length > 0 && (
            <div className="mt-3">
              <div className="mb-1.5 text-[11px] font-semibold uppercase" style={{ color: 'var(--text-muted)' }}>
                Recent Workspaces
              </div>
              <div className="flex flex-wrap gap-1.5">
                {state.settings.recent_projects.slice(0, 6).map((p) => (
                  <button
                    key={p}
                    type="button"
                    onClick={() => void saveProject(p)}
                    className="max-w-full truncate rounded-md border px-2 py-1 font-mono-code text-[11px] hover:opacity-85 cursor-pointer"
                    style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
                    title={p}
                  >
                    {p}
                  </button>
                ))}
              </div>
            </div>
          )}

          <label
            className="mt-4 flex items-center justify-between gap-3 border-t pt-3 cursor-pointer"
            style={{ borderColor: 'var(--border-subtle)' }}
          >
            <div>
              <div className="text-sm font-medium">Strict Folder Jail</div>
              <div className="text-xs" style={{ color: 'var(--text-muted)' }}>
                Block file reads, writes, and searches outside the active workspace directory.
              </div>
            </div>
            <input
              type="checkbox"
              checked={state.settings.folder_jail}
              onChange={(e) => void toggleJail(e.target.checked)}
              className="h-4 w-4 accent-sky-500"
            />
          </label>
        </section>

        <section
          className="rounded-xl border p-4"
          style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
        >
          <h2 className="mb-3 text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
            Live Runtime Tuning
          </h2>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <label className="text-xs">
              <span style={{ color: 'var(--text-muted)' }}>Approval Timeout (s)</span>
              <input
                type="number"
                min={10}
                max={3600}
                value={approvalSec}
                onChange={(e) => setApprovalSec(e.target.value)}
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs">
              <span style={{ color: 'var(--text-muted)' }}>Max Concurrency (1-32)</span>
              <input
                type="number"
                min={1}
                max={32}
                value={maxConc}
                onChange={(e) => setMaxConc(e.target.value)}
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
            <label className="text-xs">
              <span style={{ color: 'var(--text-muted)' }}>Max Output Chars</span>
              <input
                type="number"
                min={4000}
                max={500000}
                step={1000}
                value={maxOut}
                onChange={(e) => setMaxOut(e.target.value)}
                className="font-mono-code mt-1 w-full rounded-lg border px-2.5 py-1.5 text-xs"
                style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
              />
            </label>
          </div>

          <div className="mt-3 flex flex-wrap items-center justify-between gap-2">
            <span className="font-mono-code text-[11px]" style={{ color: 'var(--text-muted)' }}>
              Cache Cap: {state.settings.cache_mb} MB · Max File: {formatBytes(state.settings.max_file_size_bytes)}
              {state.connection_modes.config_ini_path ? ` · INI: ${state.connection_modes.config_ini_path}` : ''}
            </span>
            <button
              type="button"
              onClick={() => void saveRuntimeLimits()}
              className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 cursor-pointer"
            >
              <Save className="h-3.5 w-3.5" /> Save Limits
            </button>
          </div>
        </section>
      </div>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Custom System Instructions
            </h2>
            <p className="mt-0.5 text-xs" style={{ color: 'var(--text-muted)' }}>
              Injected once per MCP session (and dynamically re-injected whenever edited). Active length:{' '}
              <strong>{state.instructions_chars}</strong> chars.
            </p>
          </div>
          <button
            type="button"
            onClick={() => void saveInstructions()}
            className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 cursor-pointer"
          >
            <Save className="h-3.5 w-3.5" /> Save Instructions
          </button>
        </div>

        <div className="space-y-3">
          <label className="block text-xs">
            <span style={{ color: 'var(--text-muted)' }}>Instructions File Path (optional, relative to workspace or absolute)</span>
            <input
              value={instrFile}
              onChange={(e) => setInstrFile(e.target.value)}
              placeholder="e.g. GEMINI.md"
              className="font-mono-code mt-1 w-full rounded-lg border px-3 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          <label className="block text-xs">
            <span style={{ color: 'var(--text-muted)' }}>Additional Custom Instructions Text</span>
            <textarea
              rows={4}
              value={instrText}
              onChange={(e) => setInstrText(e.target.value)}
              placeholder="Always run make test before reporting completion..."
              className="font-mono-code mt-1 w-full rounded-lg border p-2.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          {state.instructions_err && (
            <div className="text-xs text-red-400">Instructions file error: {state.instructions_err}</div>
          )}
        </div>
      </section>

      <section
        className="rounded-xl border p-4"
        style={{ backgroundColor: 'var(--bg-card)', borderColor: 'var(--border-subtle)' }}
      >
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <KeyRound className="h-4 w-4 text-sky-400" />
            <h2 className="text-xs font-semibold uppercase tracking-wider" style={{ color: 'var(--text-secondary)' }}>
              Saved SSH Profiles ({state.settings.ssh_profiles?.length ?? 0})
            </h2>
          </div>
          {sshForm.editingExisting && (
            <button
              type="button"
              onClick={() => setSSHForm(EMPTY_SSH_FORM)}
              className="flex items-center gap-1 rounded border px-2.5 py-1 text-xs cursor-pointer"
              style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
            >
              <Plus className="h-3.5 w-3.5" /> New Profile
            </button>
          )}
        </div>

        {(state.settings.ssh_profiles?.length ?? 0) > 0 && (
          <div className="mb-4 space-y-2">
            {(state.settings.ssh_profiles ?? []).map((p) => (
              <div
                key={p.name}
                className="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2.5 text-xs"
                style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
              >
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-mono-code font-bold text-sky-400">{p.name}</span>
                    <span className="font-mono-code">
                      {p.user}@{p.host}:{p.port ?? 22}
                    </span>
                    {p.has_password && (
                      <span className="rounded bg-slate-500/20 px-1.5 py-0.5 text-[10px]">password</span>
                    )}
                    {p.has_passphrase && (
                      <span className="rounded bg-slate-500/20 px-1.5 py-0.5 text-[10px]">passphrase</span>
                    )}
                    {p.insecure_host_key && (
                      <span className="rounded bg-amber-500/20 px-1.5 py-0.5 text-[10px] text-amber-300">
                        insecure host key
                      </span>
                    )}
                  </div>
                  {(p.description || p.key_path) && (
                    <div className="mt-0.5 truncate" style={{ color: 'var(--text-muted)' }}>
                      {[p.description, p.key_path].filter(Boolean).join(' · ')}
                    </div>
                  )}
                </div>

                <div className="flex flex-wrap items-center gap-1.5">
                  <button
                    type="button"
                    disabled={sshBusy !== ''}
                    onClick={() => void trustSSHHost(p.name)}
                    className="flex items-center gap-1 rounded border px-2 py-1 text-xs disabled:opacity-50 cursor-pointer"
                    style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-strong)' }}
                  >
                    <ShieldCheck className="h-3.5 w-3.5 text-emerald-400" />
                    {sshBusy === `trust:${p.name}` ? 'Pinning...' : 'Trust Host'}
                  </button>
                  <button
                    type="button"
                    disabled={sshBusy !== ''}
                    onClick={() => void testSSHProfile(p.name)}
                    className="flex items-center gap-1 rounded border px-2 py-1 text-xs disabled:opacity-50 cursor-pointer"
                    style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-strong)' }}
                  >
                    <Zap className="h-3.5 w-3.5 text-amber-400" />
                    {sshBusy === `test:${p.name}` ? 'Testing...' : 'Test'}
                  </button>
                  <button
                    type="button"
                    onClick={() => loadProfileIntoForm(p)}
                    className="rounded border px-2 py-1 text-xs cursor-pointer"
                    style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
                  >
                    Edit
                  </button>
                  <button
                    type="button"
                    onClick={() => void deleteSSHProfile(p.name)}
                    className="rounded border border-red-500/40 bg-red-500/10 p-1 text-red-400 hover:bg-red-500/20 cursor-pointer"
                    aria-label={`Delete ${p.name}`}
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </div>
              </div>
            ))}
          </div>
        )}

        {sshDiag && (
          <div
            className="mb-4 rounded-lg border p-3 font-mono-code text-xs"
            style={{
              backgroundColor: sshDiag.ok ? 'rgba(34,197,94,0.08)' : 'rgba(239,68,68,0.08)',
              borderColor: sshDiag.ok ? 'rgba(34,197,94,0.4)' : 'rgba(239,68,68,0.4)',
            }}
          >
            <div>
              <strong>{sshDiag.ok ? 'SSH OK' : 'SSH ERROR'}</strong> · {sshDiag.target} ({sshDiag.dial_ms}ms)
            </div>
            {sshDiag.fingerprint && (
              <div className="mt-1">
                Host Key ({sshDiag.key_type}): {sshDiag.fingerprint} · Trusted: {String(sshDiag.host_trusted)}
              </div>
            )}
            {sshDiag.auth_used && <div>Auth: {sshDiag.auth_used}</div>}
            {sshDiag.server_version && <div>Server: {sshDiag.server_version}</div>}
            {sshDiag.error && <div className="mt-1 text-red-300">Error: {sshDiag.error}</div>}
          </div>
        )}

        <div
          className="grid grid-cols-1 gap-3 rounded-lg border p-3 sm:grid-cols-2 lg:grid-cols-4"
          style={{ backgroundColor: 'var(--bg-elevated)', borderColor: 'var(--border-subtle)' }}
        >
          <label className="text-xs">
            <span style={{ color: 'var(--text-muted)' }}>Profile Name</span>
            <input
              value={sshForm.name}
              disabled={sshForm.editingExisting}
              onChange={(e) => setSSHForm((f) => ({ ...f, name: e.target.value }))}
              placeholder="openwrt"
              className="font-mono-code mt-1 w-full rounded border px-2.5 py-1.5 text-xs disabled:opacity-60"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          <label className="text-xs">
            <span style={{ color: 'var(--text-muted)' }}>Host / IP</span>
            <input
              value={sshForm.host}
              onChange={(e) => setSSHForm((f) => ({ ...f, host: e.target.value }))}
              placeholder="192.168.1.1"
              className="font-mono-code mt-1 w-full rounded border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          <label className="text-xs">
            <span style={{ color: 'var(--text-muted)' }}>User</span>
            <input
              value={sshForm.user}
              onChange={(e) => setSSHForm((f) => ({ ...f, user: e.target.value }))}
              placeholder="root"
              className="font-mono-code mt-1 w-full rounded border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          <label className="text-xs">
            <span style={{ color: 'var(--text-muted)' }}>Port</span>
            <input
              type="number"
              min={1}
              max={65535}
              value={sshForm.port}
              onChange={(e) => setSSHForm((f) => ({ ...f, port: e.target.value }))}
              className="font-mono-code mt-1 w-full rounded border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          <label className="text-xs sm:col-span-2">
            <span style={{ color: 'var(--text-muted)' }}>Private Key Path (optional)</span>
            <input
              value={sshForm.key_path}
              onChange={(e) => setSSHForm((f) => ({ ...f, key_path: e.target.value }))}
              placeholder="~/.ssh/id_ed25519"
              className="font-mono-code mt-1 w-full rounded border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          <label className="text-xs">
            <span style={{ color: 'var(--text-muted)' }}>Key Passphrase</span>
            <input
              type="password"
              value={sshForm.passphrase}
              onChange={(e) => setSSHForm((f) => ({ ...f, passphrase: e.target.value }))}
              placeholder={sshForm.has_passphrase ? 'Unchanged (stored)' : 'Optional'}
              className="font-mono-code mt-1 w-full rounded border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          <label className="text-xs">
            <span style={{ color: 'var(--text-muted)' }}>Password</span>
            <input
              type="password"
              value={sshForm.password}
              onChange={(e) => setSSHForm((f) => ({ ...f, password: e.target.value }))}
              placeholder={sshForm.has_password ? 'Unchanged (stored)' : 'Optional'}
              className="font-mono-code mt-1 w-full rounded border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>
          <label className="text-xs sm:col-span-2 lg:col-span-4">
            <span style={{ color: 'var(--text-muted)' }}>Description (visible to AI)</span>
            <input
              value={sshForm.description}
              onChange={(e) => setSSHForm((f) => ({ ...f, description: e.target.value }))}
              placeholder="OpenWrt router / Ubuntu home server"
              className="mt-1 w-full rounded border px-2.5 py-1.5 text-xs"
              style={{ backgroundColor: 'var(--bg-input)', borderColor: 'var(--border-subtle)' }}
            />
          </label>

          <div className="flex flex-wrap items-center justify-between gap-3 sm:col-span-2 lg:col-span-4">
            <div className="flex flex-wrap items-center gap-4 text-xs">
              <label className="flex items-center gap-1.5 cursor-pointer">
                <input
                  type="checkbox"
                  checked={sshForm.insecure_host_key}
                  onChange={(e) => setSSHForm((f) => ({ ...f, insecure_host_key: e.target.checked }))}
                  className="accent-sky-500"
                />
                Skip host-key verification
              </label>
              {sshForm.has_passphrase && (
                <label className="flex items-center gap-1.5 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={sshForm.clear_passphrase}
                    onChange={(e) => setSSHForm((f) => ({ ...f, clear_passphrase: e.target.checked }))}
                    className="accent-red-500"
                  />
                  Clear stored passphrase
                </label>
              )}
              {sshForm.has_password && (
                <label className="flex items-center gap-1.5 cursor-pointer">
                  <input
                    type="checkbox"
                    checked={sshForm.clear_password}
                    onChange={(e) => setSSHForm((f) => ({ ...f, clear_password: e.target.checked }))}
                    className="accent-red-500"
                  />
                  Clear stored password
                </label>
              )}
            </div>

            <button
              type="button"
              disabled={!sshForm.name.trim() || !sshForm.host.trim()}
              onClick={() => void saveSSHProfile()}
              className="flex items-center gap-1.5 rounded-lg bg-sky-600 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-sky-500 disabled:opacity-40 cursor-pointer"
            >
              <Save className="h-3.5 w-3.5" /> {sshForm.editingExisting ? 'Update Profile' : 'Add Profile'}
            </button>
          </div>
        </div>
      </section>
    </div>
  );
}

