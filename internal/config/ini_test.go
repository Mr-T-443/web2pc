package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestINIConfigLoadPrecedenceAndSSHMerge(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("WEB2PC_HOME", home)
	t.Setenv("TEST_SSH_PASS", "env-secret-pw")
	t.Setenv("TEST_CF_TOK", "cf-from-env")

	// Seed config.json with an existing WebUI-created SSH profile ("webui-only")
	seed, err := Load(LoadOptions{ProjectDir: proj, TokenOverride: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.UpsertSSHProfile(SSHProfileUpdate{SSHProfile: SSHProfile{
		Name: "webui-only", Host: "10.0.0.2", User: "pi",
	}}); err != nil {
		t.Fatal(err)
	}

	iniPath := filepath.Join(home, "config.ini")
	iniBody := `
# Comment line
[server]
port = 9555
mode = permission ; inline comment
cache_mb = 32
max_concurrency = 4
log_level = debug
no_open = true

[security]
folder_jail = true

[tunnel]
cf_token_env = TEST_CF_TOK

[instructions]
text = "Line 1\nLine 2"

[safety]
strict_git = false

[ssh.openwrt]
host = 192.168.1.1
port = 22
user = root
key_path = ~/.ssh/id_ed25519
password_env = TEST_SSH_PASS
description = Router
`
	if err := os.WriteFile(iniPath, []byte(iniBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// CLI ModeOverride="yolo" must beat INI mode="permission"
	st, err := Load(LoadOptions{ConfigPath: iniPath, ProjectDir: proj, ModeOverride: "yolo"})
	if err != nil {
		t.Fatal(err)
	}
	assertLoadedINISettings(t, st, iniPath)
	assertLoadedINISSH(t, st)
}

func assertLoadedINISettings(t *testing.T, st *Store, iniPath string) {
	t.Helper()
	got := st.Get()
	if st.ConfigINIPath() != iniPath || got.Mode != ModeYOLO || !got.FolderJail {
		t.Fatalf("unexpected INI settings/precedence: %+v", got)
	}
	if got.CacheMB != 32 || got.MaxConcurrency != 4 || got.CFToken != "cf-from-env" {
		t.Fatalf("unexpected cache/concurrency/tunnel from INI: %+v", got)
	}
	if got.Safety.StrictGit || !strings.Contains(got.SystemInstructionsText, "Line 1\nLine 2") {
		t.Fatalf("unexpected safety/instructions from INI: %+v", got)
	}
}

func assertLoadedINISSH(t *testing.T, st *Store) {
	t.Helper()
	rt := st.INIRuntime()
	if rt.Port != 9555 || rt.NoOpen == nil || !*rt.NoOpen {
		t.Fatalf("unexpected runtime flags from INI: %+v", rt)
	}
	if _, ok := st.LookupSSHProfile("webui-only"); !ok {
		t.Fatal("expected existing WebUI profile preserved alongside INI profiles")
	}
	ow, ok := st.LookupSSHProfile("openwrt")
	if !ok || ow.Password != "env-secret-pw" || ow.Host != "192.168.1.1" {
		t.Fatalf("expected openwrt INI profile with env password, got %+v ok=%v", ow, ok)
	}
}

func TestINIExplicitMissingFailsAndParseProperty(t *testing.T) {
	t.Setenv("WEB2PC_HOME", t.TempDir())
	if _, err := Load(LoadOptions{ConfigPath: "/nonexistent/web2pc-config.ini", ProjectDir: t.TempDir()}); err == nil {
		t.Fatal("expected error for missing explicit ConfigPath")
	}
	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.String().Draw(rt, "raw")
		_, _ = parseINI(raw)
	})
}

func TestEnsureConfigINICreatesDefaultAndPreservesExisting(t *testing.T) {
	home := t.TempDir()
	t.Setenv("WEB2PC_HOME", home)
	wd, _ := os.Getwd()
	tmpDir := t.TempDir()
	_ = os.Chdir(tmpDir)
	defer func() { _ = os.Chdir(wd) }()

	p, err := EnsureConfigINI("")
	if err != nil {
		t.Fatal(err)
	}
	if p != filepath.Join(home, "config.ini") {
		t.Fatalf("expected global config.ini path, got %q", p)
	}
	raw, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(raw), "[server]") {
		t.Fatalf("expected valid starter config.ini, got err=%v", err)
	}
	// Existing file must not be overwritten
	custom := "[server]\nport = 9999\n"
	_ = os.WriteFile(p, []byte(custom), 0o600)
	p2, err := EnsureConfigINI("")
	if err != nil || p2 != p {
		t.Fatalf("unexpected second EnsureConfigINI: %q err=%v", p2, err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != custom {
		t.Fatalf("existing config.ini was overwritten: %q", string(got))
	}
}
