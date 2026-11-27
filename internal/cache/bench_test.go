package cache

import (
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkCacheGetFileHit(b *testing.B) {
	c := New(16, nil)
	p := filepath.Join(b.TempDir(), "test.go")
	_ = os.WriteFile(p, []byte("package main\nfunc main(){}\n"), 0o600)
	_, _, _ = c.GetFile(p, false, 1024*1024)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := c.GetFile(p, false, 1024*1024); err != nil {
			b.Fatal(err)
		}
	}
}
