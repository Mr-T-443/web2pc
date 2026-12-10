package webui

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"web2pc/internal/auth"
	"web2pc/internal/cache"
	"web2pc/internal/config"
	"web2pc/internal/execx"
	"web2pc/internal/fsops"
	"web2pc/internal/gate"
	"web2pc/internal/mcpserver"
	"web2pc/internal/safety"
	"web2pc/internal/sysinfo"
	"web2pc/internal/telemetry"
	"web2pc/internal/tunnel"

	"github.com/gorilla/websocket"
)

func newTestWebUIOnPort(t *testing.T, port int) (http.Handler, string) {
	t.Helper()
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("WEB2PC_HOME", home)
	st, err := config.Load(config.LoadOptions{ProjectDir: proj, TokenOverride: "tok123"})
	if err != nil {
		t.Fatal(err)
	}
	hub, _ := telemetry.NewHub("error", false, true, "")
	t.Cleanup(hub.Close)
	c := cache.New(8, nil)
	fsSvc := fsops.NewService(st, c)
	em := execx.NewManager(nil)
	t.Cleanup(em.StopAll)
	gm := gate.NewManager(hub)
	tm := tunnel.NewManager(home, port, "", "", nil)
	am := auth.NewManager(home, "tok123", func(r *http.Request) string { return "http://127.0.0.1:9494" })
	eval := safety.NewEvaluator(home, safety.DefaultPolicy())
	sysCol := sysinfo.NewCollector()
	ms := mcpserver.New(st, hub, c, fsSvc, em, gm, am, eval, sysCol)
	return NewServer(port, st, hub, c, gm, em, tm, am, ms, eval, sysCol).Handler(), am.AdminSecret()
}

func newTestWebUI(t *testing.T) (http.Handler, string) {
	return newTestWebUIOnPort(t, 9494)
}

func TestRouterSecurityAndEndpoints(t *testing.T) {
	h, admin := newTestWebUI(t)

	// Index served locally
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9494/", nil)
	req.Host = "127.0.0.1:9494"
	req.RemoteAddr = "127.0.0.1:55555"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), admin) || strings.Contains(rec.Body.String(), "__WEB2PC_ADMIN__") {
		t.Fatalf("GET / status=%d missing injected admin secret", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Fatalf("expected strict script-src CSP, got %q", csp)
	}

	// Non-loopback RemoteAddr must be rejected on / even with Host=127.0.0.1
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9494/", nil)
	req.Host = "127.0.0.1:9494"
	req.RemoteAddr = "203.0.113.10:55555"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for non-loopback RemoteAddr, got %d", rec.Code)
	}

	// Tunnel proxy header on / or /api/* must return 404
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9494/", nil)
	req.Host = "127.0.0.1:9494"
	req.RemoteAddr = "127.0.0.1:55555"
	req.Header.Set("Cf-Ray", "abc")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for Cf-Ray on /, got %d", rec.Code)
	}

	// /api/state requires X-Web2Pc-Admin
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9494/api/state", nil)
	req.Host = "127.0.0.1:9494"
	req.RemoteAddr = "127.0.0.1:55555"
	req.Header.Set("X-Web2Pc-Admin", admin)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state status=%d", rec.Code)
	}

	// HEAD & GET /mcp/<token> work
	for _, m := range []string{http.MethodHead, http.MethodGet} {
		req = httptest.NewRequest(m, "http://127.0.0.1:9494/mcp/tok123", nil)
		req.Host = "127.0.0.1:9494"
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s /mcp/tok123 status=%d", m, rec.Code)
		}
	}
}

func TestTelemetryDashboardAssetsAndState(t *testing.T) {
	h, admin := newTestWebUI(t)
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9494/", nil)
	req.Host = "127.0.0.1:9494"
	req.RemoteAddr = "127.0.0.1:55555"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() < 100 {
		t.Fatalf("expected embedded index.html, status=%d len=%d", rec.Code, rec.Body.Len())
	}

	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9494/api/state", nil)
	req.Host = "127.0.0.1:9494"
	req.RemoteAddr = "127.0.0.1:55555"
	req.Header.Set("X-Web2Pc-Admin", admin)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var state map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &state)
	if state["runtime"] == nil || state["timeseries"] == nil {
		t.Fatalf("expected runtime and timeseries in /api/state, got keys=%v", state)
	}
}

func TestLANModeAllowsPrivateAndRejectsTunnelAndPublicIP(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("WEB2PC_HOME", home)
	st, _ := config.Load(config.LoadOptions{ProjectDir: proj, TokenOverride: "tok123"})
	hub, _ := telemetry.NewHub("error", false, true, "")
	t.Cleanup(hub.Close)
	c := cache.New(8, nil)
	em := execx.NewManager(nil)
	t.Cleanup(em.StopAll)
	am := auth.NewManager(home, "tok123", nil)
	eval := safety.NewEvaluator(home, safety.DefaultPolicy())
	sysCol := sysinfo.NewCollector()
	fsSvc := fsops.NewService(st, c)
	gm := gate.NewManager(hub)
	tm := tunnel.NewManager(home, 9494, "", "", nil)
	ms := mcpserver.New(st, hub, c, fsSvc, em, gm, am, eval, sysCol)
	srv := NewServer(9494, st, hub, c, gm, em, tm, am, ms, eval, sysCol)
	srv.SetLAN(true)
	h := srv.Handler()

	// Private IPv4 & ULA IPv6 with hostname miboxarm:9494 allowed
	for _, remote := range []string{"192.168.1.50:55555", "[fda3:4a47:8e8c::1]:55555"} {
		req := httptest.NewRequest(http.MethodGet, "http://miboxarm:9494/", nil)
		req.Host = "miboxarm:9494"
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for LAN remote %s, got %d", remote, rec.Code)
		}
	}

	// Public WAN IP & Cloudflare Tunnel header must STILL be 404
	for _, tc := range []struct{ remote, hdr string }{
		{"203.0.113.10:55555", ""},
		{"192.168.1.50:55555", "abc-cf-ray"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://miboxarm:9494/", nil)
		req.Host = "miboxarm:9494"
		req.RemoteAddr = tc.remote
		if tc.hdr != "" {
			req.Header.Set("Cf-Ray", tc.hdr)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for remote=%s hdr=%s, got %d", tc.remote, tc.hdr, rec.Code)
		}
	}
}

func TestSSHProfileAPIInstructionsAndTerminalWebSocket(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	h, admin := newTestWebUIOnPort(t, port)
	ts := httptest.NewUnstartedServer(h)
	ts.Listener = ln
	ts.Start()
	defer ts.Close()
	hostPort := strings.TrimPrefix(ts.URL, "http://")

	postJSON := func(path, payload string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Web2Pc-Admin", admin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := postJSON("/api/ssh/profiles", `{"name":"router","host":"192.168.1.1","port":22,"user":"root","password":"secret"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/ssh/profiles status=%d", resp.StatusCode)
	}

	resp = postJSON("/api/instructions", `{"file":"","text":"Follow OpenWrt best practices."}`)
	var instrRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&instrRes)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || int(instrRes["instructions_chars"].(float64)) == 0 {
		t.Fatalf("POST /api/instructions failed: %d %+v", resp.StatusCode, instrRes)
	}

	// Start local terminal session and connect over WebSocket
	resp = postJSON("/api/sessions/start", `{"target":"local","cols":90,"rows":30}`)
	var startRes struct {
		Session execx.SessionSnapshot `json:"session"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&startRes)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || startRes.Session.ID == "" {
		t.Fatalf("POST /api/sessions/start failed: status=%d %+v", resp.StatusCode, startRes)
	}

	wsURL := "ws://" + hostPort + "/api/ws/terminal?admin=" + admin + "&id=" + startRes.Session.ID
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("websocket dial failed: %v", err)
	}
	defer conn.Close()

	_ = conn.WriteJSON(map[string]any{"type": "resize", "cols": 100, "rows": 35})
	_ = conn.WriteJSON(map[string]any{"type": "input", "data": "echo ws-ok-77\n"})

	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var acc strings.Builder
	for !strings.Contains(acc.String(), "ws-ok-77") {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("ws read error before seeing output (got %q): %v", acc.String(), err)
		}
		acc.Write(msg)
	}
}

func TestTailscaleFunnelBaseURLAndSecurity(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("WEB2PC_HOME", home)
	st, err := config.Load(config.LoadOptions{ProjectDir: proj, TokenOverride: "tok123"})
	if err != nil {
		t.Fatal(err)
	}
	hub, _ := telemetry.NewHub("error", false, true, "")
	t.Cleanup(hub.Close)
	c := cache.New(8, nil)
	fsSvc := fsops.NewService(st, c)
	em := execx.NewManager(nil)
	t.Cleanup(em.StopAll)
	gm := gate.NewManager(hub)
	tm := tunnel.NewManager(home, 9494, "", "", nil)
	var srv *Server
	am := auth.NewManager(home, "tok123", func(r *http.Request) string { return srv.BaseURL(r) })
	eval := safety.NewEvaluator(home, safety.DefaultPolicy())
	sysCol := sysinfo.NewCollector()
	ms := mcpserver.New(st, hub, c, fsSvc, em, gm, am, eval, sysCol)
	srv = NewServer(9494, st, hub, c, gm, em, tm, am, ms, eval, sysCol)
	srv.SetLAN(false)
	tsHost := "box.tail1234.ts.net"
	tsBase := "https://" + tsHost
	srv.SetPublicURL(tsBase + "/")
	h := srv.Handler()

	// OAuth metadata via Tailscale Funnel must return tsBase even with -lan=false
	req := httptest.NewRequest(http.MethodGet, "http://"+tsHost+"/.well-known/oauth-protected-resource", nil)
	req.Host = tsHost
	req.RemoteAddr = "127.0.0.1:44444"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Tailscale-Funnel-Request", "?1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /.well-known/oauth-protected-resource via Funnel, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"resource":"`+tsBase+`/mcp"`) {
		t.Fatalf("unexpected oauth resource metadata: %s", rec.Body.String())
	}

	// MCP endpoint with token via Funnel must succeed
	req = httptest.NewRequest(http.MethodGet, "http://"+tsHost+"/mcp/tok123", nil)
	req.Host = tsHost
	req.RemoteAddr = "127.0.0.1:44444"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Tailscale-Funnel-Request", "?1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /mcp/tok123 via Funnel, got %d", rec.Code)
	}

	// Admin UI / over Funnel MUST return 404 even with LAN enabled
	srv.SetLAN(true)
	req = httptest.NewRequest(http.MethodGet, "http://"+tsHost+"/", nil)
	req.Host = tsHost
	req.RemoteAddr = "127.0.0.1:44444"
	req.Header.Set("Tailscale-Funnel-Request", "?1")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on / via Funnel, got %d", rec.Code)
	}
}
