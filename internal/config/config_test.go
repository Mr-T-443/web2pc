package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func setupStore(t *testing.T, jail bool) (*Store, string) {
	t.Helper()
	t.Setenv("WEB2PC_HOME", t.TempDir())
	proj := t.TempDir()
	st, err := Load(LoadOptions{
		ProjectDir:    proj,
		TokenOverride: "test-tok",
		FolderJail:    &jail,
	})
	if err != nil {
		t.Fatal(err)
	}
	return st, proj
}

func TestModeAliasesAndDefaults(t *testing.T) {
	st, _ := setupStore(t, false)
	if st.Get().Mode != ModeYOLO || st.Get().FolderJail {
		t.Fatalf("expected yolo + jail=false defaults, got %+v", st.Get())
	}
	for in, want := range map[string]PermissionMode{"auto": ModeYOLO, "perma": ModePermission, "ro": ModeReadOnly} {
		m, err := ParseMode(in)
		if err != nil || m != want {
			t.Fatalf("ParseMode(%q)=%q,%v want %q", in, m, err, want)
		}
	}
}

func TestResolvePathJailAndSymlinks(t *testing.T) {
	st, proj := setupStore(t, true)
	if _, _, err := st.ResolvePath("sub/new.txt"); err != nil {
		t.Fatalf("inside path failed: %v", err)
	}
	for _, esc := range []string{"../escape", "a/b/../../../escape", "/etc/passwd"} {
		if _, _, err := st.ResolvePath(esc); err == nil {
			t.Fatalf("expected jail error for %q", esc)
		}
	}
	outside := t.TempDir()
	link := filepath.Join(proj, "sym")
	if os.Symlink(outside, link) == nil {
		if _, _, err := st.ResolvePath("sym/secret.txt"); err == nil {
			t.Fatal("expected symlink escape blocked")
		}
	}

	// Property test: no relative traversal string can escape when FolderJail=true
	rapid.Check(t, func(rt *rapid.T) {
		seg := rapid.StringMatching(`[a-zA-Z0-9_.-]{1,12}`).Draw(rt, "seg")
		candidate := "../" + seg + "/../../" + seg
		resolved, out, err := st.ResolvePath(candidate)
		if err == nil && (out || !strings.HasPrefix(resolved, proj)) {
			rt.Fatalf("escaped jail: %q -> %q", candidate, resolved)
		}
	})
}
