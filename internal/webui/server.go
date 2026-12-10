package webui

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"web2pc/internal/auth"
	"web2pc/internal/cache"
	"web2pc/internal/config"
	"web2pc/internal/execx"
	"web2pc/internal/gate"
	"web2pc/internal/mcpserver"
	"web2pc/internal/netinfo"
	"web2pc/internal/safety"
	"web2pc/internal/sysinfo"
	"web2pc/internal/telemetry"
	"web2pc/internal/tunnel"
)

//go:embed all:dist
var distFS embed.FS

type Server struct {
	port    int
	store   *config.Store
	hub     *telemetry.Hub
	cache   *cache.WorkspaceCache
	gate    *gate.Manager
	exec    *execx.Manager
	tunnel  *tunnel.Manager
	auth    *auth.Manager
	mcp     *mcpserver.Server
	safety  *safety.Evaluator
	sys     *sysinfo.Collector
	lan       bool
	stdio     bool
	publicURL string
	access  netinfo.AccessInfo
	picking atomic.Bool
	series  seriesRing

	lanNetsMu  sync.Mutex
	lanNetsExp time.Time
	lanNets    []*net.IPNet
}

// SetLAN enables dual-stack private-LAN access to the WebUI dashboard.
func (s *Server) SetLAN(enabled bool) { s.lan = enabled }

// SetStdio records whether stdio MCP transport is active alongside HTTP.
func (s *Server) SetStdio(enabled bool) { s.stdio = enabled }

// SetAccess stores discovered dual-stack and LAN access URLs for /api/state.
func (s *Server) SetAccess(info netinfo.AccessInfo) { s.access = info }

// SetPublicURL pins an external HTTPS base URL (such as a Tailscale Funnel URL).
func (s *Server) SetPublicURL(raw string) {
	s.publicURL = strings.TrimRight(strings.TrimSpace(raw), "/")
}

func NewServer(
	port int,
	store *config.Store,
	hub *telemetry.Hub,
	c *cache.WorkspaceCache,
	gm *gate.Manager,
	em *execx.Manager,
	tm *tunnel.Manager,
	am *auth.Manager,
	ms *mcpserver.Server,
	eval *safety.Evaluator,
	sysCol *sysinfo.Collector,
) *Server {
	return &Server{
		port: port, store: store, hub: hub, cache: c,
		gate: gm, exec: em, tunnel: tm, auth: am, mcp: ms, safety: eval, sys: sysCol,
	}
}

// StartTelemetryLoop broadcasts a single shared 2s live_tick only while dashboard tabs are connected.
func (s *Server) StartTelemetryLoop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.hub.HasSubscribers() {
				s.hub.Broadcast(telemetry.Event{Type: "live_tick", Data: s.liveSnapshot()})
			}
		}
	}
}

func (s *Server) BaseURL(r *http.Request) string {
	if reqURL := s.requestPublicBaseURL(r); reqURL != "" {
		return reqURL
	}
	if s.publicURL != "" {
		return s.publicURL
	}
	if pub := s.tunnel.State().PublicURL; pub != "" {
		return pub
	}
	if r != nil && r.Host != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		return scheme + "://" + r.Host
	}
	return fmt.Sprintf("http://127.0.0.1:%d", s.port)
}

func (s *Server) requestPublicBaseURL(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" || s.isLoopbackHost(host) {
		return ""
	}
	if s.publicURL != "" {
		if u, err := url.Parse(s.publicURL); err == nil && strings.EqualFold(host, u.Host) {
			return s.publicURL
		}
	}
	if isTailscaleHost(host) {
		return "https://" + host
	}
	if pub := s.tunnel.State().PublicURL; pub != "" {
		if u, err := url.Parse(pub); err == nil && strings.EqualFold(host, u.Host) {
			return pub
		}
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return "https://" + host
	}
	return ""
}

func isTailscaleHost(host string) bool {
	h := host
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		h = parsed
	}
	h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
	return strings.HasSuffix(h, ".ts.net") && len(h) > len(".ts.net")
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.auth.RegisterRoutes(mux)

	subDist, _ := fs.Sub(distFS, "dist")
	assetServer := http.FileServer(http.FS(subDist))

	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /assets/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		assetServer.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /favicon.svg", assetServer.ServeHTTP)

	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("GET /api/events", s.handleSSE)
	mux.HandleFunc("POST /api/mode", s.handleSetMode)
	mux.HandleFunc("POST /api/settings", s.handleSettings)
	mux.HandleFunc("POST /api/instructions", s.handleSetInstructions)
	mux.HandleFunc("POST /api/ssh/profiles", s.handleUpsertSSHProfile)
	mux.HandleFunc("DELETE /api/ssh/profiles/{name}", s.handleDeleteSSHProfile)
	mux.HandleFunc("POST /api/ssh/test", s.handleTestSSHProfile)
	mux.HandleFunc("POST /api/ssh/trust", s.handleTrustSSHHost)
	mux.HandleFunc("POST /api/project", s.handleSetProject)
	mux.HandleFunc("POST /api/pick-folder", s.handlePickFolder)
	mux.HandleFunc("POST /api/tunnel/restart", s.handleRestartTunnel)
	mux.HandleFunc("POST /api/cache/refresh", s.handleRefreshCache)
	mux.HandleFunc("POST /api/cache/clear", s.handleClearCache)
	mux.HandleFunc("POST /api/approvals/{id}", s.handleApproval)
	mux.HandleFunc("POST /api/sessions/start", s.handleStartSession)
	mux.HandleFunc("POST /api/sessions/kill", s.handleKillSession)
	mux.HandleFunc("GET /api/ws/terminal", s.handleTerminalWS)
	mux.HandleFunc("POST /api/audit/clear", s.handleClearAudit)
	mux.HandleFunc("POST /api/logs/clear", s.handleClearLogs)

	mux.HandleFunc("/mcp", s.mcp.HandleHTTPMCP)
	mux.HandleFunc("/sse", s.mcp.HandleLegacySSE)
	mux.HandleFunc("/messages", s.mcp.HandleLegacySSE)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pathToken := rewritePathToken(r)
		if !s.securityPreflight(w, r) {
			return
		}
		applyCORS(w, r.URL.Path)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !s.authorizeRequest(w, r, pathToken) {
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func rewritePathToken(r *http.Request) string {
	if !strings.HasPrefix(r.URL.Path, "/mcp/") {
		return ""
	}
	rest := strings.TrimPrefix(r.URL.Path, "/mcp/")
	if strings.Contains(rest, "/") || rest == "" {
		return ""
	}
	decoded, err := url.PathUnescape(rest)
	if err != nil {
		return ""
	}
	r.URL.Path = "/mcp"
	return decoded
}

func (s *Server) securityPreflight(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Access-Control-Request-Private-Network") == "true" {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	if !s.hostAllowed(r) {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	if s.isLoopbackHost(r.Host) && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	return true
}

func applyCORS(w http.ResponseWriter, p string) {
	if p == "/mcp" || p == "/sse" || p == "/messages" || strings.HasPrefix(p, "/.well-known/") {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS, DELETE, HEAD")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Mcp-Session-Id, x-web2pc-token, MCP-Protocol-Version")
		w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id")
		w.Header().Set("Access-Control-Max-Age", "86400")
	}
}

func isAdminPath(p string) bool {
	return p == "/" || strings.HasPrefix(p, "/assets/") || p == "/favicon.svg" || strings.HasPrefix(p, "/api/")
}

func (s *Server) authorizeRequest(w http.ResponseWriter, r *http.Request, pathToken string) bool {
	p := r.URL.Path
	if isAdminPath(p) {
		return s.authorizeAdminAPI(w, r, p)
	}
	if !isPublicPath(p) && !s.auth.Authorized(r, pathToken) {
		if p == "/mcp" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, s.BaseURL(r)))
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return false
	}
	return true
}

func (s *Server) authorizeAdminAPI(w http.ResponseWriter, r *http.Request, p string) bool {
	if !s.isLocalAdmin(r) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return false
	}
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self' ws: wss:")
	if !strings.HasPrefix(p, "/api/") {
		return true
	}
	sec := r.Header.Get("X-Web2Pc-Admin")
	if sec == "" && (p == "/api/events" || p == "/api/ws/terminal") {
		sec = r.URL.Query().Get("admin")
	}
	if !s.auth.CheckAdmin(sec) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return false
	}
	return true
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	raw, err := distFS.ReadFile("dist/index.html")
	if err != nil {
		http.Error(w, "WebUI bundle missing — run 'make web' before building", http.StatusInternalServerError)
		return
	}
	html := strings.ReplaceAll(string(raw), "__WEB2PC_ADMIN__", s.auth.AdminSecret())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(html))
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	tun := s.tunnel.State()
	stats := s.hub.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "ok",
		"version":         mcpserver.ServerVersion,
		"mode":            s.store.Mode(),
		"uptime_sec":      stats.UptimeSec,
		"tunnel_status":   tun.Status,
		"public_url":      s.publicURL,
		"mcp_sessions":    s.mcp.ActiveSessions(),
		"sse_subscribers": s.hub.SubscriberCount(),
		"goroutines":      runtime.NumGoroutine(),
	})
}

func (s *Server) connectionModes() map[string]any {
	tun := s.tunnel.State()
	lanDash := ""
	if s.lan && s.access.PrimaryURL != "" {
		lanDash = s.access.PrimaryURL
	} else if s.lan {
		if host, err := os.Hostname(); err == nil && host != "" {
			lanDash = fmt.Sprintf("http://%s:%d/", host, s.port)
		}
	}
	return map[string]any{
		"port":            s.port,
		"loopback_url":    fmt.Sprintf("http://127.0.0.1:%d/", s.port),
		"local_mcp_url":   fmt.Sprintf("http://127.0.0.1:%d/mcp/%s", s.port, s.store.Token()),
		"lan_enabled":     s.lan,
		"lan_url":         lanDash,
		"dual_stack":      s.access.DualStack,
		"hostname":        s.access.Hostname,
		"access":          s.access,
		"stdio_enabled":   s.stdio,
		"tunnel_provider": tun.Provider,
		"tunnel_mode":     tun.Mode,
		"tunnel_status":   tun.Status,
		"config_ini_path": s.store.ConfigINIPath(),
		"sse_subscribers": s.hub.SubscriberCount(),
	}
}

func (s *Server) handleState(w http.ResponseWriter, _ *http.Request) {
	tun := s.tunnel.State()
	mcpURL := ""
	if s.publicURL != "" {
		mcpURL = fmt.Sprintf("%s/mcp/%s", s.publicURL, s.store.Token())
	} else if tun.PublicURL != "" {
		mcpURL = fmt.Sprintf("%s/mcp/%s", tun.PublicURL, s.store.Token())
	}
	combinedInstr, instrErr := s.store.ResolveSystemInstructions()
	hostSnap := s.sys.Snapshot()
	statsSnap := s.hub.Stats()
	rtSnap := sysinfo.ProcessRuntime()
	s.series.Record(
		hostSnap.CPUPct, hostSnap.MemPct, rtSnap.HeapAllocMB,
		rtSnap.Goroutines, hostSnap.NetRxKBps, hostSnap.NetTxKBps,
		statsSnap.TotalCalls, statsSnap.TotalErrors, statsSnap.AvgLatencyMs,
	)
	writeJSON(w, http.StatusOK, map[string]any{
		"version":            mcpserver.ServerVersion,
		"settings":           s.store.Redacted(),
		"connection_modes":   s.connectionModes(),
		"instructions_chars": len(combinedInstr),
		"instructions_err":   instrErr,
		"platform":           runtime.GOOS + "/" + runtime.GOARCH,
		"host_info":          hostSnap,
		"runtime":            rtSnap,
		"timeseries":         s.series.Snapshot(),
		"tunnel":             tun,
		"mcp_url":            mcpURL,
		"stats":              statsSnap,
		"cache":              s.cache.Stats(),
		"clients":            s.hub.ListClients(),
		"tools":              s.mcp.Tools(),
		"tool_metrics":       s.hub.ListToolMetrics(),
		"sessions":           s.mcp.ActiveSessions(),
		"execs":              s.exec.List(),
		"pending":            s.gate.ListPending(),
		"audit":              s.hub.ListAudit(),
		"safety_events":      s.hub.ListSafety(),
		"logs":               s.hub.ListLogs(),
	})
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.hub.Subscribe()
	defer unsub()
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()

	fmt.Fprintf(w, "event: connected\ndata: {}\n\n")
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			s.writeSSEEvent(w, flusher, ev.Type, ev.Data)
		}
	}
}

func (s *Server) liveSnapshot() map[string]any {
	hostSnap := s.sys.Snapshot()
	statsSnap := s.hub.Stats()
	rtSnap := sysinfo.ProcessRuntime()
	pt := s.series.Record(
		hostSnap.CPUPct, hostSnap.MemPct, rtSnap.HeapAllocMB,
		rtSnap.Goroutines, hostSnap.NetRxKBps, hostSnap.NetTxKBps,
		statsSnap.TotalCalls, statsSnap.TotalErrors, statsSnap.AvgLatencyMs,
	)
	return map[string]any{
		"host_info":       hostSnap,
		"runtime":         rtSnap,
		"sample":          pt,
		"stats":           statsSnap,
		"cache":           s.cache.Stats(),
		"sessions":        s.mcp.ActiveSessions(),
		"sse_subscribers": s.hub.SubscriberCount(),
	}
}

func (s *Server) writeSSEEvent(w http.ResponseWriter, flusher http.Flusher, evType string, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evType, b)
	flusher.Flush()
}

func (s *Server) handleSetMode(w http.ResponseWriter, r *http.Request) {
	var body struct{ Mode config.PermissionMode `json:"mode"` }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.store.SetMode(body.Mode); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.hub.Log(telemetry.LevelInfo, "SYS", "Permission mode switched -> %s", s.store.Mode())
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted()})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FolderJail         *bool          `json:"folder_jail"`
		LogLevel           string         `json:"log_level"`
		Safety             *safety.Policy `json:"safety"`
		ApprovalTimeoutSec *int           `json:"approval_timeout_sec"`
		MaxConcurrency     *int           `json:"max_concurrency"`
		MaxOutputChars     *int           `json:"max_output_chars"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if body.FolderJail != nil {
		s.store.SetFolderJail(*body.FolderJail)
	}
	if body.Safety != nil {
		s.store.SetSafetyPolicy(*body.Safety)
		if s.safety != nil {
			s.safety.SetPolicy(*body.Safety)
		}
	}
	if body.LogLevel != "" {
		if err := s.store.SetLogLevel(body.LogLevel); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.hub.SetLevel(body.LogLevel)
	}
	if err := s.store.UpdateRuntimeLimits(body.ApprovalTimeoutSec, body.MaxConcurrency, body.MaxOutputChars); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted()})
}

func (s *Server) handleSetProject(w http.ResponseWriter, r *http.Request) {
	var body struct{ Path string `json:"path"` }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.store.SetProject(body.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	root := s.store.ProjectRoot()
	_ = s.cache.StartWatcher(root)
	go func() {
		s.cache.RefreshAll(root, true)
		s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: s.cache.Stats()})
	}()
	s.hub.Log(telemetry.LevelInfo, "SYS", "Workspace switched -> %s", root)
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted()})
}

func (s *Server) handlePickFolder(w http.ResponseWriter, r *http.Request) {
	if !s.picking.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "busy"})
		return
	}
	defer s.picking.Store(false)

	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	picked, err := pickNativeFolder(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "cancelled", "error": err.Error()})
		return
	}
	if err := s.store.SetProject(picked); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	root := s.store.ProjectRoot()
	_ = s.cache.StartWatcher(root)
	go func() {
		s.cache.RefreshAll(root, true)
		s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: s.cache.Stats()})
	}()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "settings": s.store.Redacted()})
}

func (s *Server) handleRestartTunnel(w http.ResponseWriter, _ *http.Request) {
	s.hub.Log(telemetry.LevelInfo, "TUN", "Restarting Cloudflare tunnel...")
	s.tunnel.StartAsync()
	writeJSON(w, http.StatusOK, map[string]any{"tunnel": s.tunnel.State()})
}

func (s *Server) handleRefreshCache(w http.ResponseWriter, _ *http.Request) {
	s.cache.RefreshAll(s.store.ProjectRoot(), true)
	m := s.cache.Stats()
	s.hub.Log(telemetry.LevelInfo, "CACH", "Manual cache refresh (%d files, %d KB)", m.FilesCached, m.BytesUsed/1024)
	s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: m})
	writeJSON(w, http.StatusOK, map[string]any{"cache": m})
}

func (s *Server) handleClearCache(w http.ResponseWriter, _ *http.Request) {
	s.cache.RefreshAll("", false)
	m := s.cache.Stats()
	s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: m})
	writeJSON(w, http.StatusOK, map[string]any{"cache": m})
}

func (s *Server) handleApproval(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var dec gate.Decision
	if err := json.NewDecoder(r.Body).Decode(&dec); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.gate.Decide(id, dec); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleKillSession(w http.ResponseWriter, r *http.Request) {
	var body struct{ ID string `json:"id"` }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.exec.Kill(body.ID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
}

func (s *Server) handleClearAudit(w http.ResponseWriter, _ *http.Request) {
	s.hub.ClearAudit()
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func (s *Server) handleClearLogs(w http.ResponseWriter, _ *http.Request) {
	s.hub.ClearLogs()
	writeJSON(w, http.StatusOK, map[string]string{"status": "cleared"})
}

func (s *Server) isLoopbackHost(host string) bool {
	h := strings.ToLower(host)
	p := strconv.Itoa(s.port)
	return h == "127.0.0.1:"+p || h == "localhost:"+p || h == "[::1]:"+p ||
		h == "127.0.0.1" || h == "localhost" || h == "[::1]"
}

func (s *Server) isLocalAdmin(r *http.Request) bool {
	for _, hdr := range []string{"Cf-Connecting-Ip", "Cf-Ray", "X-Forwarded-For", "X-Forwarded-Host", "Forwarded", "Tailscale-Funnel-Request"} {
		if r.Header.Get(hdr) != "" {
			return false
		}
	}
	if s.lan {
		return s.isLANHost(r.Host) && s.isLANRemote(r.RemoteAddr)
	}
	return s.isLoopbackHost(r.Host) && isLoopbackRemote(r.RemoteAddr)
}

func (s *Server) isLANHost(host string) bool {
	if s.isLoopbackHost(host) {
		return true
	}
	if isTailscaleHost(host) {
		return false
	}
	if s.publicURL != "" {
		if u, err := url.Parse(s.publicURL); err == nil && strings.EqualFold(host, u.Host) {
			return false
		}
	}
	if pub := s.tunnel.State().PublicURL; pub != "" {
		if u, err := url.Parse(pub); err == nil && strings.EqualFold(host, u.Host) {
			return false
		}
	}
	return host != "" && !strings.ContainsAny(host, " \t/\\")
}

func isLoopbackRemote(remoteAddr string) bool {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().Unmap().IsLoopback()
	}
	if addr, err := netip.ParseAddr(remoteAddr); err == nil {
		return addr.Unmap().IsLoopback()
	}
	return false
}

func (s *Server) isLANRemote(remoteAddr string) bool {
	addr, ok := parseRemoteAddr(remoteAddr)
	if !ok {
		return false
	}
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		return true
	}
	return s.inLocalInterfaceSubnet(addr)
}

func parseRemoteAddr(remoteAddr string) (netip.Addr, bool) {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().Unmap(), true
	}
	if a, err := netip.ParseAddr(remoteAddr); err == nil {
		return a.Unmap(), true
	}
	return netip.Addr{}, false
}

func (s *Server) inLocalInterfaceSubnet(addr netip.Addr) bool {
	nets := s.cachedLocalNets()
	ip := net.IP(addr.AsSlice())
	for _, ipNet := range nets {
		if ipNet.Contains(ip) {
			return true
		}
	}
	return false
}

func (s *Server) cachedLocalNets() []*net.IPNet {
	now := time.Now()
	s.lanNetsMu.Lock()
	defer s.lanNetsMu.Unlock()
	if now.Before(s.lanNetsExp) && s.lanNets != nil {
		return s.lanNets
	}
	ifaces, err := net.InterfaceAddrs()
	if err != nil {
		return s.lanNets
	}
	out := make([]*net.IPNet, 0, len(ifaces))
	for _, ifa := range ifaces {
		if ipNet, ok := ifa.(*net.IPNet); ok && !ipNet.IP.IsLoopback() {
			out = append(out, ipNet)
		}
	}
	s.lanNets = out
	s.lanNetsExp = now.Add(15 * time.Second)
	return out
}

func (s *Server) hostAllowed(r *http.Request) bool {
	if s.isLoopbackHost(r.Host) {
		return true
	}
	if isTailscaleHost(r.Host) && isLoopbackRemote(r.RemoteAddr) {
		return true
	}
	if s.publicURL != "" {
		if u, err := url.Parse(s.publicURL); err == nil && strings.EqualFold(r.Host, u.Host) {
			return true
		}
	}
	if pub := s.tunnel.State().PublicURL; pub != "" {
		if u, err := url.Parse(pub); err == nil && strings.EqualFold(r.Host, u.Host) {
			return true
		}
	}
	return s.lan && s.isLANHost(r.Host)
}

func isPublicPath(p string) bool {
	return p == "/.well-known/oauth-authorization-server" ||
		p == "/.well-known/openid-configuration" ||
		p == "/.well-known/oauth-protected-resource" ||
		strings.HasPrefix(p, "/.well-known/oauth-protected-resource/") ||
		p == "/oauth/register" || p == "/oauth/authorize" || p == "/oauth/token"
}

func pickNativeFolder(ctx context.Context) (string, error) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		ps := "Add-Type -AssemblyName System.Windows.Forms; $d = New-Object System.Windows.Forms.FolderBrowserDialog; if ($d.ShowDialog() -eq 'OK') { [Console]::Out.Write($d.SelectedPath) } else { exit 2 }"
		cmd = exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-STA", "-Command", ps)
	case "darwin":
		cmd = exec.CommandContext(ctx, "osascript", "-e", `POSIX path of (choose folder with prompt "Select project folder")`)
	default:
		cmd = exec.CommandContext(ctx, "zenity", "--file-selection", "--directory", "--title=Select project folder")
	}
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

