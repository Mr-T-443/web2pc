package fsops

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"web2pc/internal/cache"
	"web2pc/internal/config"
)

func BenchmarkFSReadCached(b *testing.B) {
	home := b.TempDir()
	proj := b.TempDir()
	b.Setenv("WEB2PC_HOME", home)
	p := filepath.Join(proj, "sample.txt")
	_ = os.WriteFile(p, []byte("line1\nline2\nline3\nline4\n"), 0o600)
	st, err := config.Load(config.LoadOptions{ProjectDir: proj, TokenOverride: "tok"})
	if err != nil {
		b.Fatal(err)
	}
	svc := NewService(st, cache.New(8, nil))
	_, _, _ = svc.Read(context.Background(), ReadParams{Path: "sample.txt"})

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := svc.Read(context.Background(), ReadParams{Path: "sample.txt"}); err != nil {
			b.Fatal(err)
		}
	}
}
