package telemetry

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Level int

const (
	LevelTrace Level = iota
	LevelDebug
	LevelInfo
	LevelWarn
	LevelError
)

const (
	maxAuditEntries = 500
	maxLogEntries   = 1000
	maxResultChars  = 4500
	maxArgsChars    = 2500
)

type Event struct {
	Type string
	Data any
}

type LogEntry struct {
	Timestamp string `json:"ts"`
	Level     string `json:"level"`
	Component string `json:"component"`
	Message   string `json:"message"`
}

// UsageMetrics stores provider-exposed token/cost telemetry plus exact payload byte sizes.
type UsageMetrics struct {
	Model        string   `json:"model,omitempty"`
	InputTokens  *int64   `json:"input_tokens,omitempty"`
	OutputTokens *int64   `json:"output_tokens,omitempty"`
	TotalTokens  *int64   `json:"total_tokens,omitempty"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
	ReqBytes     int      `json:"req_bytes,omitempty"`
	RespBytes    int      `json:"resp_bytes,omitempty"`
}

type AuditEntry struct {
	ID         string       `json:"id"`
	Timestamp  string       `json:"ts"`
	Tool       string       `json:"tool"`
	Mode       string       `json:"mode"`
	Decision   string       `json:"decision,omitempty"`
	Target     string       `json:"target"`
	SSHProfile string       `json:"ssh_profile,omitempty"`
	SSHTarget  string       `json:"ssh_target,omitempty"`
	Args       string       `json:"args"`
	Status     string       `json:"status"`
	Result     string       `json:"result,omitempty"`
	Error      string       `json:"error,omitempty"`
	Hint       string       `json:"hint,omitempty"`
	DurationMs int64        `json:"ms"`
	GateWaitMs int64        `json:"gate_wait_ms,omitempty"`
	ExecMs     int64        `json:"exec_ms,omitempty"`
	CacheHit   bool         `json:"cache_hit,omitempty"`
	Usage      UsageMetrics `json:"usage,omitempty"`
}

type ClientRecord struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Version    string    `json:"version"`
	Protocol   string    `json:"protocol"`
	Transport  string    `json:"transport"`
	Remote     string    `json:"remote"`
	FirstSeen  time.Time `json:"first_seen"`
	LastSeen   time.Time `json:"last_seen"`
	Requests   int64     `json:"requests"`
}

type ToolMetric struct {
	Name       string  `json:"name"`
	Calls      int64   `json:"calls"`
	Errors     int64   `json:"errors"`
	AvgMs      int64   `json:"avg_ms"`
	MinMs      int64   `json:"min_ms"`
	MaxMs      int64   `json:"max_ms"`
	LastMs     int64   `json:"last_ms"`
	P95Ms      int64   `json:"p95_ms"`
	TotalBytes int64   `json:"total_bytes"`
	totalMs    int64
	recentMs   [64]int64
	recentPos  int
	recentLen  int
}

type StatsSnapshot struct {
	TotalCalls     int64   `json:"total_calls"`
	TotalErrors    int64   `json:"total_errors"`
	TotalBlocked   int64   `json:"total_blocked"`
	TotalDenied    int64   `json:"total_denied"`
	SafetyBlocks   int64   `json:"safety_blocks"`
	UptimeSec      int64   `json:"uptime_sec"`
	ErrorRatePct   float64 `json:"error_rate_pct"`
	AvgLatencyMs   int64   `json:"avg_latency_ms"`
	TotalReqBytes  int64   `json:"total_req_bytes"`
	TotalRespBytes int64   `json:"total_resp_bytes"`
	TotalTokens    int64   `json:"total_tokens"`
	TotalCostUSD   float64 `json:"total_cost_usd"`
}

type SafetyEvent struct {
	Timestamp string `json:"ts"`
	Tool      string `json:"tool"`
	Action    string `json:"action"`
	RuleID    string `json:"rule_id"`
	Category  string `json:"category"`
	Target    string `json:"target"`
	Reason    string `json:"reason"`
}

type Hub struct {
	mu          sync.RWMutex
	level       atomic.Int32
	jsonLogs    bool
	useColor    bool
	stdioQuiet  bool
	logFile     *os.File
	startedAt   time.Time
	seq         atomic.Uint64
	subSeq      atomic.Uint64
	subCount    atomic.Int64
	subs        map[uint64]chan Event
	logs        []LogEntry
	logHead     int
	logCount    int
	audit       []AuditEntry
	auditHead   int
	auditCount  int
	safety      []SafetyEvent
	auditIdx    map[string]int
	clients     map[string]*ClientRecord
	toolMetrics map[string]*ToolMetric

	totalCalls     atomic.Int64
	totalErrors    atomic.Int64
	totalBlocked   atomic.Int64
	totalDenied    atomic.Int64
	safetyBlocks   atomic.Int64
	totalLatencyMs atomic.Int64
	totalReqBytes  atomic.Int64
	totalRespBytes atomic.Int64
	totalTokens    atomic.Int64
	totalCostMicro atomic.Int64
}

func NewHub(levelStr string, jsonLogs, stdioQuiet bool, logPath string) (*Hub, error) {
	h := &Hub{
		jsonLogs:    jsonLogs,
		stdioQuiet:  stdioQuiet,
		useColor:    isTTY(os.Stderr),
		startedAt:   time.Now(),
		subs:        make(map[uint64]chan Event),
		logs:        make([]LogEntry, maxLogEntries),
		audit:       make([]AuditEntry, maxAuditEntries),
		auditIdx:    make(map[string]int, maxAuditEntries),
		clients:     make(map[string]*ClientRecord),
		toolMetrics: make(map[string]*ToolMetric),
	}
	h.SetLevel(levelStr)
	if logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, fmt.Errorf("open log file %q: %w", logPath, err)
		}
		h.logFile = f
	}
	return h, nil
}

func (h *Hub) Close() {
	h.mu.Lock()
	if h.logFile != nil {
		_ = h.logFile.Close()
		h.logFile = nil
	}
	h.mu.Unlock()
}

func (h *Hub) SetLevel(s string) {
	h.level.Store(int32(parseLevel(s)))
}

func (h *Hub) Level() string {
	return levelName(Level(h.level.Load()))
}

func (h *Hub) Subscribe() (<-chan Event, func()) {
	id := h.subSeq.Add(1)
	ch := make(chan Event, 128)
	h.mu.Lock()
	h.subs[id] = ch
	h.subCount.Store(int64(len(h.subs)))
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if c, ok := h.subs[id]; ok {
			delete(h.subs, id)
			h.subCount.Store(int64(len(h.subs)))
			close(c)
		}
		h.mu.Unlock()
	}
}

// HasSubscribers reports whether any live SSE/dashboard client is listening.
func (h *Hub) HasSubscribers() bool {
	return h.subCount.Load() > 0
}

// SubscriberCount returns the number of active dashboard SSE subscribers.
func (h *Hub) SubscriberCount() int64 {
	return h.subCount.Load()
}

func (h *Hub) Broadcast(ev Event) {
	if h.subCount.Load() == 0 {
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, ch := range h.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (h *Hub) Log(lvl Level, component, format string, args ...any) {
	if int32(lvl) < h.level.Load() {
		return
	}
	msg := fmt.Sprintf(format, args...)
	entry := LogEntry{
		Timestamp: time.Now().Format("15:04:05.000"),
		Level:     levelName(lvl),
		Component: component,
		Message:   msg,
	}

	h.mu.Lock()
	h.pushLogLocked(entry)
	h.writeSinkLocked(entry)
	h.mu.Unlock()

	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "log_added", Data: entry})
	}
}

func (h *Hub) pushLogLocked(entry LogEntry) {
	if h.logCount < maxLogEntries {
		slot := (h.logHead + h.logCount) % maxLogEntries
		h.logs[slot] = entry
		h.logCount++
		return
	}
	h.logs[h.logHead] = entry
	h.logHead = (h.logHead + 1) % maxLogEntries
}

func (h *Hub) writeSinkLocked(e LogEntry) {
	var line string
	if h.jsonLogs {
		b, _ := json.Marshal(e)
		line = string(b) + "\n"
	} else if h.useColor {
		line = fmt.Sprintf("%s \x1b[%sm[%-5s]\x1b[0m [%-5s] %s\n", e.Timestamp, levelColor(e.Level), strings.ToUpper(e.Level), e.Component, e.Message)
	} else {
		line = fmt.Sprintf("%s [%-5s] [%-5s] %s\n", e.Timestamp, strings.ToUpper(e.Level), e.Component, e.Message)
	}
	if !h.stdioQuiet {
		_, _ = os.Stderr.WriteString(line)
	}
	if h.logFile != nil {
		_, _ = h.logFile.WriteString(line)
	}
}

func (h *Hub) RecordClient(id, name, version, protocol, transport, remote string) {
	if id == "" {
		id = name + "@" + remote
	}
	now := time.Now()
	h.mu.Lock()
	rec, ok := h.clients[id]
	if !ok {
		rec = &ClientRecord{
			ID:        id,
			Name:      name,
			Version:   version,
			Protocol:  protocol,
			Transport: transport,
			Remote:    remote,
			FirstSeen: now,
		}
		h.clients[id] = rec
	}
	if name != "" {
		rec.Name = name
	}
	if version != "" {
		rec.Version = version
	}
	if protocol != "" {
		rec.Protocol = protocol
	}
	if transport != "" {
		rec.Transport = transport
	}
	if remote != "" {
		rec.Remote = remote
	}
	rec.LastSeen = now
	rec.Requests++
	h.mu.Unlock()
	h.Broadcast(Event{Type: "clients_changed", Data: h.ListClients()})
}

func (h *Hub) ListClients() []ClientRecord {
	h.mu.RLock()
	out := make([]ClientRecord, 0, len(h.clients))
	for _, c := range h.clients {
		out = append(out, *c)
	}
	h.mu.RUnlock()
	slices.SortFunc(out, func(a, b ClientRecord) int {
		return b.LastSeen.Compare(a.LastSeen)
	})
	return out
}

func (h *Hub) StartAudit(entry AuditEntry) string {
	if entry.ID == "" {
		entry.ID = fmt.Sprintf("aud-%d-%d", time.Now().Unix(), h.seq.Add(1))
	}
	if entry.Timestamp == "" {
		entry.Timestamp = time.Now().Format("15:04:05")
	}
	if entry.Status == "" {
		entry.Status = "running"
	}
	entry.Args = Truncate(entry.Args, maxArgsChars)
	h.totalCalls.Add(1)

	h.mu.Lock()
	if h.auditCount < maxAuditEntries {
		slot := (h.auditHead + h.auditCount) % maxAuditEntries
		h.audit[slot] = entry
		h.auditIdx[entry.ID] = slot
		h.auditCount++
	} else {
		slot := h.auditHead
		delete(h.auditIdx, h.audit[slot].ID)
		h.audit[slot] = entry
		h.auditIdx[entry.ID] = slot
		h.auditHead = (h.auditHead + 1) % maxAuditEntries
	}
	h.mu.Unlock()

	h.Log(LevelInfo, "TOOL", "--> %-7s mode=%s target=%s ssh=%s args=%s",
		entry.Tool, entry.Mode, Truncate(entry.Target, 80), entry.SSHProfile, entry.Args)
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "audit_added", Data: entry})
		h.Broadcast(Event{Type: "stats", Data: h.Stats()})
	}
	return entry.ID
}

func (h *Hub) UpdateAudit(id string, mutate func(*AuditEntry)) {
	h.mu.Lock()
	slot, ok := h.auditIdx[id]
	if !ok {
		h.mu.Unlock()
		return
	}
	prev := h.audit[slot].Status
	mutate(&h.audit[slot])
	h.audit[slot].Result = Truncate(h.audit[slot].Result, maxResultChars)
	updated := h.audit[slot]
	if prev != updated.Status && updated.Status != "running" && updated.Status != "waiting_approval" {
		h.recordToolMetricLocked(updated.Tool, updated.Status, updated.DurationMs, int64(updated.Usage.ReqBytes+updated.Usage.RespBytes))
		h.recordCumulativeUsage(updated)
	}
	h.mu.Unlock()

	if prev != updated.Status {
		h.bumpStatusCounters(updated.Status)
		h.logAuditCompletion(updated)
	}
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "audit_updated", Data: updated})
		h.Broadcast(Event{Type: "stats", Data: h.Stats()})
		h.Broadcast(Event{Type: "tool_metrics_changed", Data: h.ListToolMetrics()})
	}
}

func (h *Hub) ClearAudit() {
	h.mu.Lock()
	h.auditHead = 0
	h.auditCount = 0
	clear(h.auditIdx)
	h.mu.Unlock()
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "audit_cleared", Data: map[string]bool{"ok": true}})
	}
}

// ClearLogs empties the in-memory diagnostic log ring buffer and notifies subscribers.
func (h *Hub) ClearLogs() {
	h.mu.Lock()
	h.logHead = 0
	h.logCount = 0
	h.mu.Unlock()
	if h.subCount.Load() > 0 {
		h.Broadcast(Event{Type: "logs_cleared", Data: map[string]bool{"ok": true}})
	}
}

func (h *Hub) ListAudit() []AuditEntry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]AuditEntry, h.auditCount)
	for i := range h.auditCount {
		idx := (h.auditHead + h.auditCount - 1 - i) % maxAuditEntries
		out[i] = h.audit[idx]
	}
	return out
}

func (h *Hub) ListLogs() []LogEntry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]LogEntry, h.logCount)
	for i := range h.logCount {
		idx := (h.logHead + h.logCount - 1 - i) % maxLogEntries
		out[i] = h.logs[idx]
	}
	return out
}

func (h *Hub) ListToolMetrics() []ToolMetric {
	h.mu.RLock()
	out := make([]ToolMetric, 0, len(h.toolMetrics))
	for _, m := range h.toolMetrics {
		cp := *m
		if cp.Calls > 0 {
			cp.AvgMs = cp.totalMs / cp.Calls
		}
		cp.P95Ms = computeP95(m.recentMs[:m.recentLen])
		out = append(out, cp)
	}
	h.mu.RUnlock()
	slices.SortFunc(out, func(a, b ToolMetric) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (h *Hub) Stats() StatsSnapshot {
	calls := h.totalCalls.Load()
	errs := h.totalErrors.Load()
	var errPct float64
	var avgMs int64
	if calls > 0 {
		errPct = float64(int(float64(errs)*1000/float64(calls))) / 10
		avgMs = h.totalLatencyMs.Load() / calls
	}
	return StatsSnapshot{
		TotalCalls:     calls,
		TotalErrors:    errs,
		TotalBlocked:   h.totalBlocked.Load(),
		TotalDenied:    h.totalDenied.Load(),
		SafetyBlocks:   h.safetyBlocks.Load(),
		UptimeSec:      int64(time.Since(h.startedAt).Seconds()),
		ErrorRatePct:   errPct,
		AvgLatencyMs:   avgMs,
		TotalReqBytes:  h.totalReqBytes.Load(),
		TotalRespBytes: h.totalRespBytes.Load(),
		TotalTokens:    h.totalTokens.Load(),
		TotalCostUSD:   float64(h.totalCostMicro.Load()) / 1e6,
	}
}

func (h *Hub) RecordSafety(ev SafetyEvent) {
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().Format("15:04:05")
	}
	if ev.Action == "block" {
		h.safetyBlocks.Add(1)
	}
	h.mu.Lock()
	h.safety = append([]SafetyEvent{ev}, h.safety...)
	if len(h.safety) > 100 {
		h.safety = slices.Clone(h.safety[:100])
	}
	h.mu.Unlock()
	h.Log(LevelWarn, "SAFE", "[%s] tool=%s rule=%s target=%s reason=%s",
		strings.ToUpper(ev.Action), ev.Tool, ev.RuleID, Truncate(ev.Target, 80), ev.Reason)
	h.Broadcast(Event{Type: "safety_event", Data: ev})
	h.Broadcast(Event{Type: "stats", Data: h.Stats()})
}

func (h *Hub) ListSafety() []SafetyEvent {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.safety) == 0 {
		return []SafetyEvent{}
	}
	return slices.Clone(h.safety)
}

func (h *Hub) recordToolMetricLocked(name, status string, ms, bytes int64) {
	m, ok := h.toolMetrics[name]
	if !ok {
		m = &ToolMetric{Name: name, MinMs: ms}
		h.toolMetrics[name] = m
	}
	m.Calls++
	m.totalMs += ms
	m.LastMs = ms
	m.TotalBytes += bytes
	if m.Calls == 1 || ms < m.MinMs {
		m.MinMs = ms
	}
	if ms > m.MaxMs {
		m.MaxMs = ms
	}
	m.recentMs[m.recentPos] = ms
	m.recentPos = (m.recentPos + 1) % len(m.recentMs)
	if m.recentLen < len(m.recentMs) {
		m.recentLen++
	}
	if status != "allowed" && status != "approved" {
		m.Errors++
	}
}

func (h *Hub) recordCumulativeUsage(u AuditEntry) {
	h.totalLatencyMs.Add(u.DurationMs)
	h.totalReqBytes.Add(int64(u.Usage.ReqBytes))
	h.totalRespBytes.Add(int64(u.Usage.RespBytes))
	if u.Usage.TotalTokens != nil {
		h.totalTokens.Add(*u.Usage.TotalTokens)
	} else if u.Usage.InputTokens != nil || u.Usage.OutputTokens != nil {
		var sum int64
		if u.Usage.InputTokens != nil {
			sum += *u.Usage.InputTokens
		}
		if u.Usage.OutputTokens != nil {
			sum += *u.Usage.OutputTokens
		}
		h.totalTokens.Add(sum)
	}
	if u.Usage.CostUSD != nil {
		h.totalCostMicro.Add(int64(*u.Usage.CostUSD * 1e6))
	}
}

func computeP95(samples []int64) int64 {
	if len(samples) == 0 {
		return 0
	}
	cp := slices.Clone(samples)
	slices.Sort(cp)
	idx := (len(cp)*95 + 99) / 100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

func (h *Hub) bumpStatusCounters(status string) {
	switch status {
	case "error", "timeout", "cancelled":
		h.totalErrors.Add(1)
	case "blocked_readonly", "blocked_jail":
		h.totalBlocked.Add(1)
		h.totalErrors.Add(1)
	case "denied":
		h.totalDenied.Add(1)
		h.totalErrors.Add(1)
	}
}

func (h *Hub) logAuditCompletion(u AuditEntry) {
	extra := ""
	if u.SSHProfile != "" || u.SSHTarget != "" {
		extra = fmt.Sprintf(" ssh=%s(%s)", u.SSHProfile, u.SSHTarget)
	}
	if u.Decision != "" {
		extra += " dec=" + u.Decision
	}
	switch u.Status {
	case "allowed", "approved":
		h.Log(LevelInfo, "OK", "<-- %-7s %s (%dms, exec=%dms, wait=%dms, cache=%v)%s",
			u.Tool, u.Status, u.DurationMs, u.ExecMs, u.GateWaitMs, u.CacheHit, extra)
	case "denied", "timeout":
		h.Log(LevelWarn, "DENY", "<-- %-7s [%s] (%dms, wait=%dms) %s%s",
			u.Tool, u.Status, u.DurationMs, u.GateWaitMs, u.Error, extra)
	case "waiting_approval":
		h.Log(LevelInfo, "GATE", "||| %-7s waiting approval: %s%s", u.Tool, u.Target, extra)
	default:
		h.Log(LevelError, "ERR", "<-- %-7s [%s] (%dms) %s | %s%s", u.Tool, u.Status, u.DurationMs, u.Error, u.Hint, extra)
	}
}

func Truncate(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	return s[:limit] + "\n...[truncated]"
}

func parseLevel(s string) Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "trace":
		return LevelTrace
	case "debug":
		return LevelDebug
	case "warn":
		return LevelWarn
	case "error":
		return LevelError
	default:
		return LevelInfo
	}
}

func levelName(l Level) string {
	switch l {
	case LevelTrace:
		return "trace"
	case LevelDebug:
		return "debug"
	case LevelWarn:
		return "warn"
	case LevelError:
		return "error"
	default:
		return "info"
	}
}

func levelColor(l string) string {
	switch l {
	case "trace":
		return "90"
	case "debug":
		return "36"
	case "warn":
		return "33"
	case "error":
		return "31"
	default:
		return "32"
	}
}

func isTTY(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && (st.Mode()&os.ModeCharDevice) != 0
}
