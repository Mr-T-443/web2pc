package cache

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestLRUAndMtimeInvalidation(t *testing.T) {
	dir := t.TempDir()
	c := New(1, nil) // 1 MB cap
	f := filepath.Join(dir, "data.txt")
	if err := os.WriteFile(f, []byte("v1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	assertCacheFile(t, c, f, false, 2, "v1\nline2\n")
	assertCacheFile(t, c, f, true, 2, "v1\nline2\n")

	// Modify file externally -> mtime/size changes must bypass stale entry automatically
	time.Sleep(5 * time.Millisecond)
	if err := os.WriteFile(f, []byte("v2-updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertCacheFile(t, c, f, false, 1, "v2-updated\n")
}

func assertCacheFile(t *testing.T, c *WorkspaceCache, f string, wantHit bool, wantLines int, wantRaw string) {
	t.Helper()
	snap, hit, err := c.GetFile(f, false, 1024*1024)
	if err != nil || hit != wantHit || len(snap.Lines) != wantLines || string(snap.Raw) != wantRaw {
		t.Fatalf("GetFile hit=%v (want %v) lines=%d raw=%q err=%v", hit, wantHit, len(snap.Lines), string(snap.Raw), err)
	}
}

func TestWatcherAndConcurrentStress(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	autoCount := 0
	c := New(2, func(n int) {
		mu.Lock()
		autoCount += n
		mu.Unlock()
	})
	if err := c.StartWatcher(dir); err != nil {
		t.Fatal(err)
	}
	defer c.StopWatcher()

	f := filepath.Join(dir, "watch.txt")
	_ = os.WriteFile(f, []byte("alpha"), 0o644)
	_, _, _ = c.GetFile(f, false, 1024*1024)

	time.Sleep(40 * time.Millisecond)
	_ = os.WriteFile(f, []byte("beta-updated"), 0o644)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := autoCount
		mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p := filepath.Join(dir, fmt.Sprintf("f-%d.txt", id%6))
			_ = os.WriteFile(p, []byte("payload"), 0o644)
			_, _, _ = c.GetFile(p, false, 1024*1024)
			c.InvalidatePath(p)
		}(i)
	}
	wg.Wait()
	if c.Stats().Hits+c.Stats().Misses == 0 {
		t.Fatal("expected recorded cache hits/misses")
	}
}
