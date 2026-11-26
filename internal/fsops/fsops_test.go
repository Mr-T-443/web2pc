package fsops

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"web2pc/internal/cache"
	"web2pc/internal/config"
)

func newTestFS(t *testing.T) *Service {
	t.Helper()
	t.Setenv("WEB2PC_HOME", t.TempDir())
	jail := true
	st, err := config.Load(config.LoadOptions{
		ProjectDir:    t.TempDir(),
		TokenOverride: "tok",
		FolderJail:    &jail,
	})
	if err != nil {
		t.Fatal(err)
	}
	return NewService(st, cache.New(8, nil))
}

func TestReadAndWriteCache(t *testing.T) {
	svc := newTestFS(t)
	ctx := context.Background()

	content := "alpha\nbeta\ngamma\n"
	if _, err := svc.Write(WriteParams{Path: "src/app.txt", Content: &content}); err != nil {
		t.Fatal(err)
	}
	out1, hit1, err := svc.Read(ctx, ReadParams{Path: "src/app.txt", Start: 2, End: 3})
	if err != nil || hit1 || !strings.Contains(out1, "beta") || strings.Contains(out1, "alpha") {
		t.Fatalf("read1 hit=%v out=%q err=%v", hit1, out1, err)
	}
	if _, hit2, err := svc.Read(ctx, ReadParams{Path: "src/app.txt", Start: 1, End: 2}); err != nil || !hit2 {
		t.Fatalf("read2 expected cache hit, got hit=%v err=%v", hit2, err)
	}
}

func TestEditSearchAndManage(t *testing.T) {
	svc := newTestFS(t)
	ctx := context.Background()
	content := "alpha\nbeta\ngamma\n"
	_, _ = svc.Write(WriteParams{Path: "src/app.txt", Content: &content})

	rep := "BETA"
	if dryOut, err := svc.Write(WriteParams{Path: "src/app.txt", Old: "beta", New: &rep, DryRun: true}); err != nil || !strings.Contains(dryOut, "+BETA") {
		t.Fatalf("dry_run failed: %q err=%v", dryOut, err)
	}
	if _, err := svc.Write(WriteParams{Path: "src/app.txt", Old: "beta", New: &rep}); err != nil {
		t.Fatal(err)
	}
	if sOut, _, err := svc.Search(ctx, SearchParams{Query: "BETA"}); err != nil || !strings.Contains(sOut, "src/app.txt:2: BETA") {
		t.Fatalf("search got %q err=%v", sOut, err)
	}
	if _, err := svc.Manage(ctx, ManageParams{Op: "rm", Path: ".", Recursive: true}); err == nil {
		t.Fatal("expected error deleting root")
	}
	if _, err := svc.Manage(ctx, ManageParams{Op: "rm", Path: "src", Recursive: true}); err != nil {
		t.Fatalf("rm src failed: %v", err)
	}
}

func TestSSRFIPBlocking(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "::1"} {
		if !IsBlockedIP(netip.MustParseAddr(s)) {
			t.Fatalf("expected %s blocked", s)
		}
	}
	if IsBlockedIP(netip.MustParseAddr("1.1.1.1")) {
		t.Fatal("1.1.1.1 should be allowed")
	}
	svc := newTestFS(t)
	if _, err := svc.FetchURL(context.Background(), "http://example.com"); err == nil {
		t.Fatal("expected http:// rejected")
	}
}
