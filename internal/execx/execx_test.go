package execx

import (
	"context"
	"strings"
	"testing"
)

func TestRunOnceAndInteractiveSession(t *testing.T) {
	m := NewManager(nil)
	defer m.StopAll()
	dir := t.TempDir()

	out, err := m.Execute(context.Background(), ExecParams{Cmd: "echo hello-exec"}, dir)
	if err != nil || !strings.Contains(out, "hello-exec") || !strings.Contains(out, "Exit code: 0") {
		t.Fatalf("RunOnce got %q err=%v", out, err)
	}

	// Persistent session (PTY or pipe fallback) preserves cwd/env across send calls
	startOut, err := m.Execute(context.Background(), ExecParams{Action: "start", WaitMs: 200}, dir)
	if err != nil {
		t.Fatalf("Start session failed: %v", err)
	}
	list := m.List()
	if len(list) != 1 {
		t.Fatalf("expected 1 session, got %d", len(list))
	}
	sid := list[0].ID
	_ = startOut

	sendOut, err := m.Execute(context.Background(), ExecParams{
		Action: "send", ID: sid, Input: "export W2P_VAR=ok42 && echo $W2P_VAR\n", WaitMs: 250,
	}, dir)
	if err != nil || !strings.Contains(sendOut, "ok42") {
		t.Fatalf("Send session got %q err=%v", sendOut, err)
	}

	if _, err := m.Execute(context.Background(), ExecParams{Action: "kill", ID: sid}, dir); err != nil {
		t.Fatalf("Kill failed: %v", err)
	}
}
