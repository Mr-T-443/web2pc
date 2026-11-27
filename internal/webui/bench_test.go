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

func newBenchWebUIServer(b *testing.B, home, proj string) (http.Handler, string) {
	b.Helper()
	st, err := config.Load(config.LoadOptions{ProjectDir: proj, TokenOverride: "tok123"})
	if err != nil {
		b.Fatal(err)
	}
	hub, _ := telemetry.NewHub("error", false, true, "")
	b.Cleanup(hub.Close)
	c := cache.New(8, nil)
	em := execx.NewManager(nil)
	b.Cleanup(em.StopAll)
	am := auth.NewManager(home, "tok123", nil)
	eval := safety.NewEvaluator(home, safety.DefaultPolicy())
	sysCol := sysinfo.NewCollector()
	fsSvc := fsops.NewService(st, c)
	gm := gate.NewManager(hub)
	tm := tunnel.NewManager(home, 9494, "", "", nil)
	ms := mcpserver.New(st, hub, c, fsSvc, em, gm, am, eval, sysCol)
	srv := NewServer(9494, st, hub, c, gm, em, tm, am, ms, eval, sysCol)
	srv.SetLAN(true)
	return srv.Handler(), am.AdminSecret()
}

func BenchmarkWebUILANRequestGUA(b *testing.B) {
	home := b.TempDir()
	proj := b.TempDir()
	b.Setenv("WEB2PC_HOME", home)
	h, admin := newBenchWebUIServer(b, home, proj)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		req := httptest.NewRequest(http.MethodGet, "http://miboxarm:9494/api/state", nil)
		req.Host = "miboxarm:9494"
		// Exercises inLocalInterfaceSubnet fallback path (non-RFC1918 GUA)
		req.RemoteAddr = "[2001:db8::1]:55555"
		req.Header.Set("X-Web2Pc-Admin", admin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	}
}
