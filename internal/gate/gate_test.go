package gate

import (
	"context"
	"errors"
	"testing"
	"time"

	"web2pc/internal/config"
	"web2pc/internal/telemetry"
)

func TestCheckModeFlows(t *testing.T) {
	hub, err := telemetry.NewHub("error", false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	gm := NewManager(hub)

	// YOLO allows immediately
	stYOLO := config.Settings{Mode: config.ModeYOLO, ApprovalTimeoutSec: 1}
	if status, err := gm.CheckMode(context.Background(), stYOLO, "a1", "exec", "ls", "", "", "{}", true); err != nil || status != "allowed" {
		t.Fatalf("yolo failed: status=%s err=%v", status, err)
	}

	// ReadOnly blocks mutating tools
	stRO := config.Settings{Mode: config.ModeReadOnly}
	if status, err := gm.CheckMode(context.Background(), stRO, "a2", "write", "a.txt", "", "", "{}", true); err == nil || status != "blocked_readonly" {
		t.Fatalf("readonly expected block, got status=%s err=%v", status, err)
	}

	// Permission approve + timeout
	ch, unsub := hub.Subscribe()
	defer unsub()
	go func() {
		for ev := range ch {
			if ev.Type == "pending_added" {
				req := ev.Data.(PendingRequest)
				_ = gm.Decide(req.ID, Decision{Approved: true})
				return
			}
		}
	}()
	stPerm := config.Settings{Mode: config.ModePermission, ApprovalTimeoutSec: 2}
	if status, err := gm.CheckMode(context.Background(), stPerm, "a3", "write", "a.txt", "Write", "+hi", "{}", true); err != nil || status != "approved" {
		t.Fatalf("permission approve failed: status=%s err=%v", status, err)
	}

	stTimeout := config.Settings{Mode: config.ModePermission, ApprovalTimeoutSec: 0}
	if _, err := gm.RequestApproval(context.Background(), "a4", "write", "b.txt", "Write", "+hi", "{}", 25*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	_ = stTimeout
}
