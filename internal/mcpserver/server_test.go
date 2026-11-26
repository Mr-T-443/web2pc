package mcpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

func newTestMCPServer(t *testing.T) (*Server, *config.Store) {
	t.Helper()
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("WEB2PC_HOME", home)
	st, err := config.Load(config.LoadOptions{ProjectDir: proj, TokenOverride: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	hub, _ := telemetry.NewHub("error", false, true, "")
	t.Cleanup(hub.Close)
	c := cache.New(8, nil)
	fsSvc := fsops.NewService(st, c)
	execMgr := execx.NewManager(nil)
	t.Cleanup(execMgr.StopAll)
	gm := gate.NewManager(hub)
	am := auth.NewManager(home, "tok", nil)
	eval := safety.NewEvaluator(home, safety.DefaultPolicy())
	sysCol := sysinfo.NewCollector()
	return New(st, hub, c, fsSvc, execMgr, gm, am, eval, sysCol), st
}

func rpcPost(t *testing.T, srv *Server, payload string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	srv.HandleHTTPMCP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestStreamableHTTPInitializeToolsAndExec(t *testing.T) {
	srv, _ := newTestMCPServer(t)

	initResp := rpcPost(t, srv, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2026-07-28","capabilities":{},"clientInfo":{"name":"test-client","version":"1.0"}}}`)
	if initResp["error"] != nil {
		t.Fatalf("initialize error: %+v", initResp)
	}
	instr, _ := initResp["result"].(map[string]any)["instructions"].(string)
	if !strings.Contains(instr, "YOLO mode") || !strings.Contains(instr, "Do not ask for additional user permission") {
		t.Fatalf("expected explicit YOLO authorization in initialize instructions, got %q", instr)
	}

	listResp := rpcPost(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 5 {
		t.Fatalf("expected 5 tools, got %d", len(tools))
	}

	// Direct execution in YOLO default mode: first call injects HostTime + HostSys + Mode banner
	execResp := rpcPost(t, srv, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"exec","arguments":{"cmd":"echo mcp-ok"}}}`)
	txt := execResp["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt, "mcp-ok") || !strings.Contains(txt, "[HostTime:") || !strings.Contains(txt, "[HostSys static") || !strings.Contains(txt, "[Mode: yolo |") {
		t.Fatalf("expected HostTime + HostSys + Mode: yolo on first call, got %q", txt)
	}
}

func TestHostContextAndSafetyHook(t *testing.T) {
	srv, st := newTestMCPServer(t)

	// First call gets HostSys + Mode banner, second call in same session omits both
	_ = rpcPost(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"exec","arguments":{"cmd":"echo one"}}}`)
	r2 := rpcPost(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"exec","arguments":{"cmd":"echo two"}}}`)
	txt2 := r2["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt2, "[HostTime:") || strings.Contains(txt2, "[HostSys static") || strings.Contains(txt2, "[Mode:") {
		t.Fatalf("expected HostTime without repeated HostSys/Mode on second call, got %q", txt2)
	}

	// Mid-session mode change updates initialize instructions and injects new Mode banner on next tool call
	_ = st.SetMode(config.ModeReadOnly)
	initRO := rpcPost(t, srv, `{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"2026-07-28","capabilities":{},"clientInfo":{"name":"test-client","version":"1.0"}}}`)
	instrRO, _ := initRO["result"].(map[string]any)["instructions"].(string)
	if !strings.Contains(instrRO, "EXECUTION MODE: READ-ONLY") {
		t.Fatalf("expected dynamic READ-ONLY instructions on initialize, got %q", instrRO)
	}
	roRead := rpcPost(t, srv, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read","arguments":{"path":"."}}}`)
	roTxt := roRead["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(roTxt, "[Mode: readonly |") {
		t.Fatalf("expected [Mode: readonly banner after mid-session switch, got %q", roTxt)
	}

	// Read-only mode blocks write
	wrResp := rpcPost(t, srv, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"write","arguments":{"path":"x.txt","content":"hi"}}}`)
	if wrResp["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected isError=true in readonly mode, got %+v", wrResp)
	}

	// Switch back to YOLO: next tool call announces YOLO mode again, and safety hook still blocks catastrophic command
	_ = st.SetMode(config.ModeYOLO)
	yoloRead := rpcPost(t, srv, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"exec","arguments":{"cmd":"echo back-to-yolo"}}}`)
	yoloTxt := yoloRead["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(yoloTxt, "[Mode: yolo |") {
		t.Fatalf("expected [Mode: yolo banner after switching back to YOLO, got %q", yoloTxt)
	}
	blkResp := rpcPost(t, srv, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"exec","arguments":{"cmd":"rm -rf /"}}}`)
	blkTxt := blkResp["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if blkResp["result"].(map[string]any)["isError"] != true || !strings.Contains(blkTxt, "safety hook") {
		t.Fatalf("expected safety hook block in YOLO mode, got %+v", blkResp)
	}
}
