export type PermissionMode = 'yolo' | 'permission' | 'readonly';
export type LogLevel = 'trace' | 'debug' | 'info' | 'warn' | 'error';

export interface SafetyPolicy {
  enabled: boolean;
  block_destructive: boolean;
  block_system_paths: boolean;
  block_credentials: boolean;
  escalate_high_risk: boolean;
  strict_git: boolean;
}

export interface SSHProfile {
  name: string;
  host: string;
  port?: number;
  user?: string;
  key_path?: string;
  passphrase?: string;
  password?: string;
  has_passphrase?: boolean;
  has_password?: boolean;
  insecure_host_key?: boolean;
  description?: string;
}

export interface SSHTestResult {
  ok: boolean;
  target: string;
  profile?: string;
  dial_ms: number;
  server_version?: string;
  fingerprint?: string;
  key_type?: string;
  host_trusted: boolean;
  auth_used?: string;
  error?: string;
}

export interface Settings {
  mode: PermissionMode;
  project_root: string;
  recent_projects: string[];
  folder_jail: boolean;
  cache_mb: number;
  max_concurrency: number;
  max_file_size_bytes: number;
  max_output_chars: number;
  approval_timeout_sec: number;
  log_level: LogLevel;
  cf_token?: string;
  cf_bin?: string;
  safety: SafetyPolicy;
  ssh_profiles?: SSHProfile[];
  system_instructions_file?: string;
  system_instructions_text?: string;
}

export interface ConnectionModes {
  port: number;
  loopback_url: string;
  local_mcp_url: string;
  lan_enabled: boolean;
  lan_url: string;
  stdio_enabled: boolean;
  tunnel_provider: string;
  tunnel_mode: string;
  tunnel_status: string;
  config_ini_path: string;
  sse_subscribers: number;
}

export interface StaticInfo {
  hostname: string;
  os: string;
  platform?: string;
  platform_version?: string;
  kernel?: string;
  arch: string;
  cpu_model?: string;
  cores: number;
  threads: number;
}

export interface DiskSummary {
  mount: string;
  fs_type?: string;
  kind?: string;
  total_gb: number;
  used_gb: number;
  free_gb: number;
  used_pct: number;
}

export interface NetSummary {
  name: string;
  up: boolean;
  ipv4: boolean;
  ipv6: boolean;
  rx_bytes: number;
  tx_bytes: number;
  rx_kbps: number;
  tx_kbps: number;
  packets_recv: number;
  packets_sent: number;
  err_in: number;
  err_out: number;
}

export interface HostSnapshot {
  static: StaticInfo;
  live_at: string;
  cpu_pct: number;
  load_1: number;
  load_5: number;
  load_15: number;
  mem_total_mb: number;
  mem_used_mb: number;
  mem_avail_mb: number;
  mem_pct: number;
  swap_total_mb: number;
  swap_used_mb: number;
  swap_pct: number;
  net_rx_kbps: number;
  net_tx_kbps: number;
  uptime_sec: number;
  disks?: DiskSummary[];
  nets?: NetSummary[];
}

export interface RuntimeStats {
  pid: number;
  go_version: string;
  num_cpu: number;
  heap_alloc_mb: number;
  sys_mb: number;
  heap_objects: number;
  goroutines: number;
  num_gc: number;
  last_gc_pause_ms: number;
}

export interface TelemetryPoint {
  ts: number;
  cpu_pct: number;
  mem_pct: number;
  heap_mb: number;
  goroutines: number;
  net_rx_kbps: number;
  net_tx_kbps: number;
  calls_delta: number;
  errors_delta: number;
  avg_ms: number;
}

export interface TunnelState {
  provider: string;
  mode: string;
  status: string;
  public_url: string;
  error?: string;
  restarts: number;
  binary?: string;
}

export interface StatsSnapshot {
  total_calls: number;
  total_errors: number;
  total_blocked: number;
  total_denied: number;
  safety_blocks: number;
  uptime_sec: number;
  error_rate_pct: number;
  avg_latency_ms: number;
  total_req_bytes: number;
  total_resp_bytes: number;
  total_tokens: number;
  total_cost_usd: number;
}

export interface HotFile {
  path: string;
  hits: number;
  bytes: number;
}

export interface CacheMetrics {
  files: number;
  dirs: number;
  trees: number;
  bytes_used: number;
  bytes_cap: number;
  hits: number;
  misses: number;
  hit_rate: number;
  evictions: number;
  auto_invalidations: number;
  manual_refreshes: number;
  avg_hit_us: number;
  avg_miss_us: number;
  watcher_active: boolean;
  hot_files: HotFile[];
}

export interface ClientRecord {
  id: string;
  name: string;
  version: string;
  protocol: string;
  transport: string;
  remote: string;
  first_seen: string;
  last_seen: string;
  requests: number;
}

export interface ToolDescriptor {
  name: string;
  description: string;
  mode: string;
}

export interface ToolMetric {
  name: string;
  calls: number;
  errors: number;
  avg_ms: number;
  min_ms: number;
  max_ms: number;
  last_ms: number;
  p95_ms: number;
  total_bytes: number;
}

export interface ExecSession {
  id: string;
  kind: string;
  profile?: string;
  command: string;
  host?: string;
  status: string;
  exit_code?: number;
  started_at: string;
}

export interface PendingRequest {
  id: string;
  audit_id: string;
  tool: string;
  target: string;
  summary: string;
  preview?: string;
  args?: string;
  created_at: string;
}

export interface UsageMetrics {
  model?: string;
  input_tokens?: number;
  output_tokens?: number;
  total_tokens?: number;
  cost_usd?: number;
  req_bytes?: number;
  resp_bytes?: number;
}

export interface AuditEntry {
  id: string;
  ts: string;
  tool: string;
  mode: string;
  decision?: string;
  target: string;
  ssh_profile?: string;
  ssh_target?: string;
  args: string;
  status: string;
  result?: string;
  error?: string;
  hint?: string;
  ms: number;
  gate_wait_ms?: number;
  exec_ms?: number;
  cache_hit?: boolean;
  usage?: UsageMetrics;
}

export interface SafetyEvent {
  ts: string;
  tool: string;
  action: string;
  rule_id: string;
  category: string;
  target: string;
  reason: string;
}

export interface LogEntry {
  ts: string;
  level: LogLevel;
  component: string;
  message: string;
}

export interface DashboardState {
  version: string;
  settings: Settings;
  connection_modes: ConnectionModes;
  instructions_chars: number;
  instructions_err: string;
  platform: string;
  host_info: HostSnapshot;
  runtime: RuntimeStats;
  timeseries: TelemetryPoint[];
  tunnel: TunnelState;
  mcp_url: string;
  stats: StatsSnapshot;
  cache: CacheMetrics;
  clients: ClientRecord[];
  tools: ToolDescriptor[];
  tool_metrics: ToolMetric[];
  sessions: number;
  execs: ExecSession[];
  pending: PendingRequest[];
  audit: AuditEntry[];
  safety_events: SafetyEvent[];
  logs: LogEntry[];
}

export interface LiveTickPayload {
  host_info: HostSnapshot;
  runtime: RuntimeStats;
  sample: TelemetryPoint;
  stats: StatsSnapshot;
  cache: CacheMetrics;
  sessions: number;
  sse_subscribers: number;
}

export type NavTab =
  | 'overview'
  | 'approvals'
  | 'activity'
  | 'system'
  | 'terminal'
  | 'logs'
  | 'settings';

