package webui

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
)

func newTestWebUI(t *testing.T) (*Server, string) {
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
	tm := tunnel.NewManager(home, 9494, "", "", nil)
	am := auth.NewManager(home, "tok123", func(r *http.Request) string { return "http://127.0.0.1:9494" })
	eval := safety.NewEvaluator(home, safety.DefaultPolicy())
	sysCol := sysinfo.NewCollector()
	ms := mcpserver.New(st, hub, c, fsSvc, em, gm, am, eval, sysCol)
	return NewServer(9494, st, hub, c, gm, em, tm, am, ms, eval, sysCol), am.AdminSecret()
}

func TestRouterSecurityAndEndpoints(t *testing.T) {
	srv, admin := newTestWebUI(t)
	h := srv.Handler()

	// Index served locally
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9494/", nil)
	req.Host = "127.0.0.1:9494"
	req.RemoteAddr = "127.0.0.1:55555"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status=%d", rec.Code)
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

	// PublicMCPHandler must NOT expose /api/state or /
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9494/api/state", nil)
	req.Host = "127.0.0.1:9494"
	req.RemoteAddr = "127.0.0.1:55555"
	rec = httptest.NewRecorder()
	srv.PublicMCPHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected PublicMCPHandler to return 404 for /api/state, got %d", rec.Code)
	}
}
