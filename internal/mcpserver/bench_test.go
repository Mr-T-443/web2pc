package mcpserver

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"web2pc/internal/auth"
	"web2pc/internal/cache"
	"web2pc/internal/config"
	"web2pc/internal/execx"
	"web2pc/internal/fsops"
	"web2pc/internal/gate"
	"web2pc/internal/safety"
	"web2pc/internal/sysinfo"
	"web2pc/internal/telemetry"
)

func newBenchServer(b *testing.B) *Server {
	b.Helper()
	home := b.TempDir()
	proj := b.TempDir()
	b.Setenv("WEB2PC_HOME", home)
	_ = os.WriteFile(filepath.Join(proj, "sample.go"), []byte("package main\nfunc main() { println(\"hello\") }\n"), 0o600)
	_ = os.WriteFile(filepath.Join(proj, "rules.md"), []byte("Always verify builds."), 0o600)

	st, err := config.Load(config.LoadOptions{
		ProjectDir:             proj,
		TokenOverride:          "bench-tok",
		SystemInstructionsFile: "rules.md",
		SystemInstructionsText: "Be concise.",
	})
	if err != nil {
		b.Fatal(err)
	}
	hub, _ := telemetry.NewHub("info", false, true, "")
	b.Cleanup(hub.Close)
	c := cache.New(16, nil)
	fsSvc := fsops.NewService(st, c)
	execMgr := execx.NewManager(nil)
	b.Cleanup(execMgr.StopAll)
	gm := gate.NewManager(hub)
	am := auth.NewManager(home, "bench-tok", nil)
	eval := safety.NewEvaluator(home, safety.DefaultPolicy())
	sysCol := sysinfo.NewCollector()
	return New(st, hub, c, fsSvc, execMgr, gm, am, eval, sysCol)
}

func BenchmarkMCPReadCached(b *testing.B) {
	srv := newBenchServer(b)
	payload := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"path":"sample.go"}}}`)
	// Warm session & cache
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	srv.HandleHTTPMCP(httptest.NewRecorder(), req)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		rec := httptest.NewRecorder()
		srv.HandleHTTPMCP(rec, r)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d", rec.Code)
		}
	}
}

func BenchmarkMCPBatchReadParallel(b *testing.B) {
	srv := newBenchServer(b)
	payload := []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read","arguments":{"paths":["sample.go","rules.md","sample.go","rules.md"]}}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		rec := httptest.NewRecorder()
		srv.HandleHTTPMCP(rec, r)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d", rec.Code)
		}
	}
}
