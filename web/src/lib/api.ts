export function getAdminSecret(): string {
  const el = document.querySelector<HTMLMetaElement>('meta[name="web2pc-admin"]');
  return el?.content ?? '';
}

export async function apiRequest<T>(path: string, body?: unknown, method?: string): Promise<T> {
  const init: RequestInit = {
    method: method ?? (body !== undefined ? 'POST' : 'GET'),
    headers: {
      'Content-Type': 'application/json',
      'X-Web2Pc-Admin': getAdminSecret(),
    },
  };
  if (body !== undefined) {
    init.body = JSON.stringify(body);
  }
  const res = await fetch(path, init);
  const data = (await res.json().catch(() => ({}))) as { error?: string } & T;
  if (!res.ok) {
    throw new Error(data.error || `${res.status} ${res.statusText}`);
  }
  return data;
}

export function formatDuration(sec: number): string {
  if (!sec || sec < 0) return '0s';
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  const s = Math.floor(sec % 60);
  if (d > 0) return `${d}d ${h}h ${m}m`;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${s}s`;
  return `${s}s`;
}

export function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let idx = 0;
  let val = bytes;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val >= 100 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`;
}

export function formatRate(kbps: number): string {
  if (!kbps || kbps < 0.1) return '0 KB/s';
  if (kbps >= 1024) return `${(kbps / 1024).toFixed(2)} MB/s`;
  return `${kbps.toFixed(1)} KB/s`;
}

export function formatCount(n: number): string {
  if (!n) return '0';
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`;
  return String(n);
}

export function prettyJSON(raw: string): string {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw || '{}';
  }
}

export function statusTone(status: string): 'ok' | 'warn' | 'danger' | 'info' {
  if (status === 'allowed' || status === 'approved' || status === 'online' || status === 'exited') {
    return 'ok';
  }
  if (status === 'running') {
    return 'info';
  }
  if (
    status === 'waiting_approval' ||
    status === 'starting' ||
    status === 'restarting' ||
    status === 'confirm' ||
    status === 'warn'
  ) {
    return 'warn';
  }
  return 'danger';
}

