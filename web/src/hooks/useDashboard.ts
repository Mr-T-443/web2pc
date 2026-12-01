import { useCallback, useEffect, useState } from 'react';
import { apiRequest, getAdminSecret } from '../lib/api';
import type {
  AuditEntry,
  CacheMetrics,
  ClientRecord,
  DashboardState,
  LiveTickPayload,
  LogEntry,
  PendingRequest,
  SafetyEvent,
  StatsSnapshot,
  ToolMetric,
  TunnelState,
} from '../types/api';

export interface ToastItem {
  id: number;
  message: string;
  tone: 'info' | 'ok' | 'error';
}

function normalizeState(data: DashboardState): DashboardState {
  return {
    ...data,
    settings: {
      ...data.settings,
      recent_projects: data.settings?.recent_projects ?? [],
      ssh_profiles: data.settings?.ssh_profiles ?? [],
    },
    host_info: {
      ...data.host_info,
      disks: data.host_info?.disks ?? [],
      nets: data.host_info?.nets ?? [],
    },
    cache: {
      ...data.cache,
      hot_files: data.cache?.hot_files ?? [],
    },
    timeseries: data.timeseries ?? [],
    clients: data.clients ?? [],
    tools: data.tools ?? [],
    tool_metrics: data.tool_metrics ?? [],
    execs: data.execs ?? [],
    pending: data.pending ?? [],
    audit: data.audit ?? [],
    safety_events: data.safety_events ?? [],
    logs: data.logs ?? [],
  };
}

export function useDashboard() {
  const [state, setState] = useState<DashboardState | null>(null);
  const [sseConnected, setSseConnected] = useState(false);
  const [toasts, setToasts] = useState<ToastItem[]>([]);
  const [theme, setTheme] = useState<'dark' | 'light'>(() => {
    const saved = localStorage.getItem('web2pc-theme');
    return saved === 'light' ? 'light' : 'dark';
  });

  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
    localStorage.setItem('web2pc-theme', theme);
  }, [theme]);

  const notify = useCallback((message: string, tone: ToastItem['tone'] = 'info') => {
    const id = Date.now() + Math.floor(Math.random() * 1000);
    setToasts((prev) => [...prev.slice(-3), { id, message, tone }]);
    window.setTimeout(() => {
      setToasts((prev) => prev.filter((t) => t.id !== id));
    }, 3400);
  }, []);

  const refresh = useCallback(async () => {
    try {
      const data = await apiRequest<DashboardState>('/api/state');
      setState(normalizeState(data));
    } catch (err) {
      notify(err instanceof Error ? err.message : 'Failed to load state', 'error');
    }
  }, [notify]);

  useEffect(() => {
    const es = new EventSource(`/api/events?admin=${encodeURIComponent(getAdminSecret())}`);

    es.addEventListener('connected', () => {
      setSseConnected(true);
      void refresh();
    });

    es.onerror = () => {
      setSseConnected(false);
    };

    es.addEventListener('state', () => void refresh());
    es.addEventListener('execs_changed', () => void refresh());

    es.addEventListener('tunnel_changed', (e) => {
      const tunnel = JSON.parse((e as MessageEvent).data) as TunnelState;
      setState((prev) => (prev ? { ...prev, tunnel } : prev));
      void refresh();
    });

    es.addEventListener('live_tick', (e) => {
      const tick = JSON.parse((e as MessageEvent).data) as LiveTickPayload;
      setState((prev) => {
        if (!prev) return prev;
        const nextSeries = [...prev.timeseries];
        const last = nextSeries[nextSeries.length - 1];
        if (!last || last.ts !== tick.sample.ts) {
          nextSeries.push(tick.sample);
          if (nextSeries.length > 120) nextSeries.shift();
        }
        return {
          ...prev,
          host_info: { ...tick.host_info, disks: tick.host_info?.disks ?? [], nets: tick.host_info?.nets ?? [] },
          runtime: tick.runtime,
          stats: tick.stats,
          cache: { ...tick.cache, hot_files: tick.cache?.hot_files ?? [] },
          sessions: tick.sessions,
          connection_modes: {
            ...prev.connection_modes,
            sse_subscribers: tick.sse_subscribers,
          },
          timeseries: nextSeries,
        };
      });
    });

    es.addEventListener('stats', (e) => {
      const stats = JSON.parse((e as MessageEvent).data) as StatsSnapshot;
      setState((prev) => (prev ? { ...prev, stats } : prev));
    });

    es.addEventListener('cache_changed', (e) => {
      const cache = JSON.parse((e as MessageEvent).data) as CacheMetrics;
      setState((prev) => (prev ? { ...prev, cache: { ...cache, hot_files: cache?.hot_files ?? [] } } : prev));
    });

    es.addEventListener('clients_changed', (e) => {
      const clients = JSON.parse((e as MessageEvent).data) as ClientRecord[];
      setState((prev) => (prev ? { ...prev, clients: clients ?? [] } : prev));
    });

    es.addEventListener('tool_metrics_changed', (e) => {
      const tool_metrics = JSON.parse((e as MessageEvent).data) as ToolMetric[];
      setState((prev) => (prev ? { ...prev, tool_metrics: tool_metrics ?? [] } : prev));
    });

    es.addEventListener('pending_added', (e) => {
      const req = JSON.parse((e as MessageEvent).data) as PendingRequest;
      setState((prev) => {
        if (!prev) return prev;
        const filtered = prev.pending.filter((p) => p.id !== req.id);
        return { ...prev, pending: [...filtered, req] };
      });
      notify(`Approval required: ${req.tool} — ${req.summary}`, 'info');
    });

    es.addEventListener('pending_resolved', (e) => {
      const { id } = JSON.parse((e as MessageEvent).data) as { id: string };
      setState((prev) => (prev ? { ...prev, pending: prev.pending.filter((p) => p.id !== id) } : prev));
    });

    es.addEventListener('audit_added', (e) => {
      const entry = JSON.parse((e as MessageEvent).data) as AuditEntry;
      setState((prev) => {
        if (!prev) return prev;
        const rest = prev.audit.filter((a) => a.id !== entry.id);
        return { ...prev, audit: [entry, ...rest].slice(0, 500) };
      });
    });

    es.addEventListener('audit_updated', (e) => {
      const entry = JSON.parse((e as MessageEvent).data) as AuditEntry;
      setState((prev) => {
        if (!prev) return prev;
        const idx = prev.audit.findIndex((a) => a.id === entry.id);
        const next = [...prev.audit];
        if (idx >= 0) next[idx] = entry;
        else next.unshift(entry);
        return { ...prev, audit: next.slice(0, 500) };
      });
    });

    es.addEventListener('audit_cleared', () => {
      setState((prev) => (prev ? { ...prev, audit: [] } : prev));
    });

    es.addEventListener('log_added', (e) => {
      const entry = JSON.parse((e as MessageEvent).data) as LogEntry;
      setState((prev) => (prev ? { ...prev, logs: [entry, ...prev.logs].slice(0, 1000) } : prev));
    });

    es.addEventListener('logs_cleared', () => {
      setState((prev) => (prev ? { ...prev, logs: [] } : prev));
    });

    es.addEventListener('safety_event', (e) => {
      const ev = JSON.parse((e as MessageEvent).data) as SafetyEvent;
      setState((prev) => (prev ? { ...prev, safety_events: [ev, ...(prev.safety_events ?? [])].slice(0, 100) } : prev));
    });

    return () => {
      es.close();
    };
  }, [notify, refresh]);

  return {
    state,
    sseConnected,
    toasts,
    theme,
    toggleTheme: () => setTheme((t) => (t === 'dark' ? 'light' : 'dark')),
    notify,
    refresh,
  };
}

