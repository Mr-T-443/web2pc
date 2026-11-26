package webui

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"web2pc/internal/auth"
	"web2pc/internal/cache"
	"web2pc/internal/config"
	"web2pc/internal/ddns"
	"web2pc/internal/execx"
	"web2pc/internal/gate"
	"web2pc/internal/mcpserver"
	"web2pc/internal/openwrt"
	"web2pc/internal/safety"
	"web2pc/internal/sysinfo"
	"web2pc/internal/telemetry"
	"web2pc/internal/tunnel"
)

//go:embed static/index.html
var staticFS embed.FS

type Server struct {
	port    int
	store   *config.Store
	hub     *telemetry.Hub
	cache   *cache.WorkspaceCache
	gate    *gate.Manager
	exec    *execx.Manager
	tunnel  *tunnel.Manager
	ddns    *ddns.Manager
	owrt    *openwrt.Manager
	auth    *auth.Manager
	mcp     *mcpserver.Server
	safety  *safety.Evaluator
	sys     *sysinfo.Collector
	picking atomic.Bool
}

func (s *Server) SetConnectivityManagers(d *ddns.Manager, o *openwrt.Manager) {
	s.ddns = d
	s.owrt = o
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

func (s *Server) BaseURL(r *http.Request) string {
	st := s.store.Get()
	if st.ConnectivityMode == config.ConnectivityDDNS && s.ddns != nil {
		if pub := s.ddns.State().PublicURL; pub != "" {
			if u, err := url.Parse(pub); err == nil {
				return u.Scheme + "://" + u.Host
			}
		}
	}
	if pub := s.tunnel.State().PublicURL; pub != "" {
		return pub
	}
	if r != nil && r.Host != "" {
		return "http://" + r.Host
	}
	return fmt.Sprintf("http://127.0.0.1:%d", s.port)
}

// PublicMCPHandler mounts ONLY MCP & OAuth endpoints for external DDNS TLS listeners.
func (s *Server) PublicMCPHandler() http.Handler {
	mux := http.NewServeMux()
	s.auth.RegisterRoutes(mux)
	mux.HandleFunc("/mcp", s.mcp.HandleHTTPMCP)
	mux.HandleFunc("/sse", s.mcp.HandleLegacySSE)
	mux.HandleFunc("/messages", s.mcp.HandleLegacySSE)
	wrapped := s.wrapMiddleware(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		wrapped.ServeHTTP(w, r)
	})
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.auth.RegisterRoutes(mux)

	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("GET /api/events", s.handleSSE)
	mux.HandleFunc("POST /api/mode", s.handleSetMode)
	mux.HandleFunc("POST /api/connectivity", s.handleSetConnectivity)
	mux.HandleFunc("POST /api/settings", s.handleSettings)
	mux.HandleFunc("POST /api/project", s.handleSetProject)
	mux.HandleFunc("POST /api/pick-folder", s.handlePickFolder)
	mux.HandleFunc("POST /api/tunnel/restart", s.handleRestartTunnel)
	mux.HandleFunc("POST /api/cache/refresh", s.handleRefreshCache)
	mux.HandleFunc("POST /api/cache/clear", s.handleClearCache)
	mux.HandleFunc("POST /api/approvals/{id}", s.handleApproval)
	mux.HandleFunc("POST /api/sessions/kill", s.handleKillSession)
	mux.HandleFunc("POST /api/audit/clear", s.handleClearAudit)

	mux.HandleFunc("/mcp", s.mcp.HandleHTTPMCP)
	mux.HandleFunc("/sse", s.mcp.HandleLegacySSE)
	mux.HandleFunc("/messages", s.mcp.HandleLegacySSE)
	return s.wrapMiddleware(mux)
}

func (s *Server) wrapMiddleware(mux *http.ServeMux) http.Handler {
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

func (s *Server) authorizeRequest(w http.ResponseWriter, r *http.Request, pathToken string) bool {
	p := r.URL.Path
	if p == "/" || strings.HasPrefix(p, "/api/") {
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
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'")
	if !strings.HasPrefix(p, "/api/") {
		return true
	}
	sec := r.Header.Get("X-Web2Pc-Admin")
	if sec == "" && p == "/api/events" {
		sec = r.URL.Query().Get("admin")
	}
	if !s.auth.CheckAdmin(sec) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return false
	}
	return true
}

func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "UI missing", http.StatusInternalServerError)
		return
	}
	html := strings.ReplaceAll(string(raw), "__WEB2PC_ADMIN__", s.auth.AdminSecret())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(html))
}

func (s *Server) handleState(w http.ResponseWriter, _ *http.Request) {
	st := s.store.Get()
	tun := s.tunnel.State()
	mcpURL := ""
	if st.ConnectivityMode == config.ConnectivityDDNS && s.ddns != nil {
		mcpURL = s.ddns.State().PublicURL
	} else if tun.PublicURL != "" {
		mcpURL = fmt.Sprintf("%s/mcp/%s", tun.PublicURL, s.store.Token())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":      s.store.Redacted(),
		"platform":      runtime.GOOS + "/" + runtime.GOARCH,
		"host_info":     s.sys.Snapshot(),
		"tunnel":        tun,
		"ddns":          s.ddnsState(),
		"openwrt":       s.openwrtStatus(),
		"mcp_url":       mcpURL,
		"stats":        s.hub.Stats(),
		"cache":        s.cache.Stats(),
		"clients":      s.hub.ListClients(),
		"tools":        s.mcp.Tools(),
		"tool_metrics": s.hub.ListToolMetrics(),
		"sessions":     s.mcp.ActiveSessions(),
		"execs":        s.exec.List(),
		"pending":       s.gate.ListPending(),
		"audit":         s.hub.ListAudit(),
		"safety_events": s.hub.ListSafety(),
		"logs":          s.hub.ListLogs(),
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

	ch, unsub := s.hub.Subscribe()
	defer unsub()
	keepalive := time.NewTicker(20 * time.Second)
	defer keepalive.Stop()
	liveTicker := time.NewTicker(2 * time.Second)
	defer liveTicker.Stop()

	fmt.Fprintf(w, "event: connected\ndata: {}\n\n")
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case <-liveTicker.C:
			s.writeSSEEvent(w, flusher, "live_tick", s.liveSnapshot())
		case ev, open := <-ch:
			if !open {
				return
			}
			s.writeSSEEvent(w, flusher, ev.Type, ev.Data)
		}
	}
}

func (s *Server) liveSnapshot() map[string]any {
	return map[string]any{
		"host_info": s.sys.Snapshot(),
		"stats":     s.hub.Stats(),
		"cache":     s.cache.Stats(),
		"sessions":  s.mcp.ActiveSessions(),
		"ddns":      s.ddnsState(),
		"openwrt":   s.openwrtStatus(),
	}
}

func (s *Server) ddnsState() any {
	if s.ddns == nil {
		return nil
	}
	return s.ddns.State()
}

func (s *Server) openwrtStatus() any {
	if s.owrt == nil {
		return nil
	}
	return s.owrt.Status()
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
	s.hub.Log(telemetry.LevelInfo, "SYS", "Permission mode switched -> %s", s.store.Get().Mode)
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted()})
}

func (s *Server) handleSetConnectivity(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ConnectivityMode config.ConnectivityMode `json:"connectivity_mode"`
		DDNS             *config.DDNSConfig      `json:"ddns"`
		OpenWrt          *config.OpenWrtConfig   `json:"openwrt"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if err := s.store.SetConnectivity(body.ConnectivityMode, body.DDNS, body.OpenWrt); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	st := s.store.Get()
	s.applyConnectivitySwitch(st)
	writeJSON(w, http.StatusOK, map[string]any{"settings": s.store.Redacted(), "ddns": s.ddnsState(), "openwrt": s.openwrtStatus()})
}

func (s *Server) applyConnectivitySwitch(st config.Settings) {
	if st.ConnectivityMode == config.ConnectivityDDNS {
		s.tunnel.Stop()
		if s.ddns != nil {
			s.ddns.StartAsync(st.DDNS, st.OpenWrt, s.store.Token())
		}
		s.hub.Log(telemetry.LevelInfo, "NET", "Connectivity switched -> Direct DDNS (%s)", st.DDNS.Hostname)
		return
	}
	if s.ddns != nil {
		s.ddns.Stop(context.Background(), st.OpenWrt)
	}
	s.tunnel.StartAsync()
	s.hub.Log(telemetry.LevelInfo, "NET", "Connectivity switched -> Cloudflare Tunnel")
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FolderJail *bool          `json:"folder_jail"`
		LogLevel   string         `json:"log_level"`
		Safety     *safety.Policy `json:"safety"`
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
	root := s.store.Get().ProjectRoot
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
	root := s.store.Get().ProjectRoot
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
	s.cache.RefreshAll(s.store.Get().ProjectRoot, true)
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

func (s *Server) isLoopbackHost(host string) bool {
	h := strings.ToLower(host)
	p := strconv.Itoa(s.port)
	return h == "127.0.0.1:"+p || h == "localhost:"+p || h == "[::1]:"+p ||
		h == "127.0.0.1" || h == "localhost" || h == "[::1]"
}

func (s *Server) isLocalAdmin(r *http.Request) bool {
	if !s.isLoopbackHost(r.Host) || !isLoopbackRemote(r.RemoteAddr) {
		return false
	}
	for _, hdr := range []string{"Cf-Connecting-Ip", "Cf-Ray", "X-Forwarded-For", "X-Forwarded-Host", "Forwarded"} {
		if r.Header.Get(hdr) != "" {
			return false
		}
	}
	return true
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

func (s *Server) hostAllowed(r *http.Request) bool {
	if s.isLoopbackHost(r.Host) {
		return true
	}
	if pub := s.tunnel.State().PublicURL; pub != "" {
		if u, err := url.Parse(pub); err == nil && strings.EqualFold(r.Host, u.Host) {
			return true
		}
	}
	st := s.store.Get()
	if st.ConnectivityMode == config.ConnectivityDDNS && st.DDNS.Hostname != "" {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		return strings.EqualFold(host, st.DDNS.Hostname)
	}
	return false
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
