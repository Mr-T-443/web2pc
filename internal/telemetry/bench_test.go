package telemetry

import (
	"testing"
)

func BenchmarkHubLogFullBuffer(b *testing.B) {
	hub, err := NewHub("info", false, true, "")
	if err != nil {
		b.Fatal(err)
	}
	defer hub.Close()
	for range maxLogEntries {
		hub.Log(LevelInfo, "TOOL", "seed line")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		hub.Log(LevelInfo, "TOOL", "--> read mode=yolo seq=%d", i)
	}
}

func BenchmarkHubAuditLifecycleNoSub(b *testing.B) {
	hub, err := NewHub("info", false, true, "")
	if err != nil {
		b.Fatal(err)
	}
	defer hub.Close()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		id := hub.StartAudit(AuditEntry{
			Tool: "read", Mode: "yolo", Target: "main.go", Args: `{"path":"main.go"}`,
		})
		hub.UpdateAudit(id, func(e *AuditEntry) {
			e.Status = "allowed"
			e.Decision = "auto-yolo"
			e.DurationMs = 1
			e.Result = "ok"
			e.CacheHit = true
		})
	}
}
