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
	if !strings.Contains(instr, "YOLO mode") || !strings.Contains(instr, "Do not ask for additional user permission") || !strings.Contains(instr, "NEVER paste source files") {
		t.Fatalf("expected explicit YOLO + anti-code-dump authorization in initialize instructions, got %q", instr)
	}

	listResp := rpcPost(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 6 {
		t.Fatalf("expected 6 tools, got %d", len(tools))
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

func TestParallelToolsAndBatchDAG(t *testing.T) {
	srv, _ := newTestMCPServer(t)

	// 1. Parallel write(files=[...])
	wr := rpcPost(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write","arguments":{"files":[{"path":"a.txt","content":"alpha"},{"path":"b.txt","content":"beta"}]}}}`)
	wrTxt := wr["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(wrTxt, "[OK]  a.txt") || !strings.Contains(wrTxt, "[OK]  b.txt") {
		t.Fatalf("expected parallel write success, got %q", wrTxt)
	}

	// 2. Parallel read(paths=[...]) twice -> second call hits cache
	_ = rpcPost(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read","arguments":{"paths":["a.txt","b.txt"]}}}`)
	rd := rpcPost(t, srv, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","arguments":{"paths":["a.txt","b.txt"]}}}`)
	rdTxt := rd["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(rdTxt, "alpha") || !strings.Contains(rdTxt, "beta") {
		t.Fatalf("expected parallel read contents, got %q", rdTxt)
	}
	if srv.cache.Stats().Hits == 0 {
		t.Fatalf("expected cache hits after second parallel read, got %+v", srv.cache.Stats())
	}

	// 3. Parallel exec(cmds=[...]) & DAG batch(steps=[...])
	ex := rpcPost(t, srv, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"exec","arguments":{"cmds":["echo c1","echo c2"]}}}`)
	exTxt := ex["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(exTxt, "c1") || !strings.Contains(exTxt, "c2") {
		t.Fatalf("expected parallel exec outputs, got %q", exTxt)
	}
	dag := rpcPost(t, srv, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"batch","arguments":{"steps":[{"id":"w","tool":"write","args":{"path":"dag.txt","content":"dag-ok"}},{"id":"r","tool":"read","args":{"path":"dag.txt"},"depends_on":["w"]}]}}}`)
	dagTxt := dag["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(dagTxt, "[OK] w") || !strings.Contains(dagTxt, "[OK] r") {
		t.Fatalf("expected DAG batch output, got %q", dagTxt)
	}
}

func TestClientEphemeralPortDedup(t *testing.T) {
	srv, _ := newTestMCPServer(t)
	for i := range 3 {
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":10,"method":"tools/list","params":{}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.RemoteAddr = "127.0.0.1:" + string(rune('5'+i)) + "0001"
		rec := httptest.NewRecorder()
		srv.HandleHTTPMCP(rec, req)
	}
	if len(srv.hub.ListClients()) > 2 {
		t.Fatalf("expected deduplicated clients, got %d", len(srv.hub.ListClients()))
	}
}

func TestSystemInstructionsAndProviderUsageExtraction(t *testing.T) {
	srv, st := newTestMCPServer(t)
	if err := st.UpsertSSHProfile(config.SSHProfileUpdate{SSHProfile: config.SSHProfile{
		Name: "pi-lab", Host: "10.0.0.5", User: "pi", Description: "edge node", Password: "do-not-leak-password",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSystemInstructions("", "Rule Alpha: prefer concise outputs."); err != nil {
		t.Fatal(err)
	}

	initResp := rpcPost(t, srv, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2026-07-28","capabilities":{},"clientInfo":{"name":"test-client","version":"1.0"}}}`)
	instr := initResp["result"].(map[string]any)["instructions"].(string)
	assertInitializeInstructions(t, instr)
	assertDynamicSystemInstructions(t, srv, st)
	assertExtractedAuditUsage(t, srv.hub.ListAudit())
}

func assertInitializeInstructions(t *testing.T, instr string) {
	t.Helper()
	if !strings.Contains(instr, "Rule Alpha") || !strings.Contains(instr, `pi-lab (pi@10.0.0.5:22) - edge node`) {
		t.Fatalf("instructions missing expected content: %q", instr)
	}
	if strings.Contains(instr, "do-not-leak-password") {
		t.Fatalf("secret password leaked in initialize instructions")
	}
}

func assertDynamicSystemInstructions(t *testing.T, srv *Server, st *config.Store) {
	t.Helper()
	r1 := rpcPost(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read","arguments":{"path":"."},"_meta":{"model":"test-model","usage":{"input_tokens":120,"output_tokens":30,"total_tokens":150,"cost_usd":0.0012}}}}`)
	txt1 := r1["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt1, "Rule Alpha") {
		t.Fatalf("expected custom system instructions injected on first call, got %q", txt1)
	}
	r2 := rpcPost(t, srv, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read","arguments":{"path":"."}}}`)
	txt2 := r2["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(txt2, "Rule Alpha") {
		t.Fatalf("expected zero repeated custom instructions on unchanged call, got %q", txt2)
	}
	if err := st.SetSystemInstructions("", "Rule Beta: updated live."); err != nil {
		t.Fatal(err)
	}
	r3 := rpcPost(t, srv, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read","arguments":{"path":"."}}}`)
	txt3 := r3["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt3, "Rule Beta") {
		t.Fatalf("expected updated system instructions mid-session, got %q", txt3)
	}
}

func assertExtractedAuditUsage(t *testing.T, aud []telemetry.AuditEntry) {
	t.Helper()
	if len(aud) != 3 {
		t.Fatalf("expected 3 audit entries, got %d", len(aud))
	}
	firstCall := aud[2]
	if firstCall.Usage.InputTokens == nil || *firstCall.Usage.InputTokens != 120 {
		t.Fatalf("expected extracted InputTokens=120, got %+v", firstCall.Usage)
	}
	if firstCall.Usage.CostUSD == nil || *firstCall.Usage.CostUSD != 0.0012 {
		t.Fatalf("expected extracted CostUSD=0.0012, got %+v", firstCall.Usage)
	}
	if aud[0].Usage.InputTokens != nil || aud[0].Usage.RespBytes == 0 {
		t.Fatalf("expected nil tokens and non-zero RespBytes when provider omits _meta, got %+v", aud[0].Usage)
	}
}
