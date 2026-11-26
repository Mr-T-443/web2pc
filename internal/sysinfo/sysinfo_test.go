package sysinfo

import (
	"strings"
	"testing"
	"time"
)

func TestNowHeaderAndCompactSummary(t *testing.T) {
	c := NewCollector()
	h1 := c.NowHeader()
	if !strings.HasPrefix(h1, "[HostTime: ") || !strings.Contains(h1, time.Now().Format("2006-01-02")) {
		t.Fatalf("unexpected NowHeader: %q", h1)
	}

	sum := c.CompactSummary()
	if !strings.Contains(sum, "[HostSys static") || !strings.Contains(sum, "OS:") || !strings.Contains(sum, "CPU:") {
		t.Fatalf("unexpected CompactSummary: %q", sum)
	}
	snap := c.Snapshot()
	if snap.Static.Arch == "" || snap.LiveAt.IsZero() {
		t.Fatalf("incomplete Snapshot: %+v", snap)
	}
}
