package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func setupProfileStore(t *testing.T) (*Store, string) {
	t.Helper()
	t.Setenv("WEB2PC_HOME", t.TempDir())
	proj := t.TempDir()
	st, err := Load(LoadOptions{ProjectDir: proj, TokenOverride: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	return st, proj
}

func TestSSHProfileCRUDAndSecretPreservation(t *testing.T) {
	st, proj := setupProfileStore(t)
	err := st.UpsertSSHProfile(SSHProfileUpdate{SSHProfile: SSHProfile{
		Name: "openwrt", Host: "192.168.1.1", Port: 2222, User: "root",
		KeyPath: "~/.ssh/id_ed25519", Passphrase: "secret-pass", Password: "secret-pwd",
		Description: "16MB/128MB router",
	}})
	if err != nil {
		t.Fatalf("UpsertSSHProfile failed: %v", err)
	}

	err = st.UpsertSSHProfile(SSHProfileUpdate{SSHProfile: SSHProfile{
		Name: "openwrt", Host: "192.168.1.2", Port: 22, User: "admin", Passphrase: redactedSentinel,
	}})
	if err != nil {
		t.Fatalf("partial UpsertSSHProfile failed: %v", err)
	}

	got, ok := st.LookupSSHProfile("OPENWRT")
	if !ok || got.Host != "192.168.1.2" {
		t.Fatalf("expected updated host and case-insensitive lookup, got %+v ok=%v", got, ok)
	}
	if got.Passphrase != "secret-pass" || got.Password != "secret-pwd" {
		t.Fatalf("expected preserved secrets, got %+v", got)
	}

	red := st.Redacted()
	if len(red.SSHProfiles) != 1 || red.SSHProfiles[0].Passphrase != redactedSentinel || !red.SSHProfiles[0].HasPassword {
		t.Fatalf("unexpected redaction result: %+v", red.SSHProfiles)
	}
	assertProfileReloadAndClear(t, proj)
}

func assertProfileReloadAndClear(t *testing.T, proj string) {
	t.Helper()
	reloaded, err := Load(LoadOptions{ProjectDir: proj, TokenOverride: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	rg, ok := reloaded.LookupSSHProfile("openwrt")
	if !ok || rg.Password != "secret-pwd" {
		t.Fatalf("expected persisted profile across Load, got %+v ok=%v", rg, ok)
	}
	if err := reloaded.UpsertSSHProfile(SSHProfileUpdate{
		SSHProfile: SSHProfile{Name: "openwrt", Host: "192.168.1.2"}, ClearPassword: true,
	}); err != nil {
		t.Fatal(err)
	}
	rg2, _ := reloaded.LookupSSHProfile("openwrt")
	if rg2.Password != "" || rg2.Passphrase != "secret-pass" {
		t.Fatalf("expected only password cleared, got %+v", rg2)
	}
	if err := reloaded.DeleteSSHProfile("openwrt"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.LookupSSHProfile("openwrt"); ok {
		t.Fatal("expected deleted profile missing")
	}
}

func TestSystemInstructionsTextOnlyAndMissingFile(t *testing.T) {
	st, _ := setupProfileStore(t)
	if err := st.SetSystemInstructions("", "Always run make audit"); err != nil {
		t.Fatal(err)
	}
	comb, ferr := st.ResolveSystemInstructions()
	if ferr != "" || !strings.Contains(comb, "Always run make audit") {
		t.Fatalf("text-only mismatch: comb=%q ferr=%q", comb, ferr)
	}
	if strings.Contains(comb, "Instructions File") {
		t.Fatalf("unexpected file header in text-only output: %q", comb)
	}
	if err := st.SetSystemInstructions("missing.md", ""); err == nil {
		t.Fatal("expected error for missing instructions file")
	}
}

func TestSystemInstructionsCombinedAndDynamicReload(t *testing.T) {
	st, proj := setupProfileStore(t)
	fPath := filepath.Join(proj, "rules.md")
	if err := os.WriteFile(fPath, []byte("Version 1 rule"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSystemInstructions("rules.md", "Extra text rule"); err != nil {
		t.Fatal(err)
	}
	comb, ferr := st.ResolveSystemInstructions()
	if ferr != "" || !strings.Contains(comb, "Version 1 rule") || !strings.Contains(comb, "Extra text rule") {
		t.Fatalf("combined mismatch: comb=%q ferr=%q", comb, ferr)
	}
	if err := os.WriteFile(fPath, []byte("Version 2 rule"), 0o600); err != nil {
		t.Fatal(err)
	}
	comb2, _ := st.ResolveSystemInstructions()
	if !strings.Contains(comb2, "Version 2 rule") || InstructionsDigest(comb) == InstructionsDigest(comb2) {
		t.Fatalf("expected live disk reload and changed digest: %q", comb2)
	}
}

func TestSSHProfileValidationProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		name := rapid.StringMatching(`[a-zA-Z0-9._-]{1,20}`).Draw(rt, "name")
		port := rapid.IntRange(-10, 70000).Draw(rt, "port")
		host := rapid.StringMatching(`[a-z0-9.-]{0,15}`).Draw(rt, "host")
		prof, err := validateProfileInput(SSHProfile{Name: name, Host: host, Port: port})
		if err != nil {
			return
		}
		if prof.Port < 1 || prof.Port > 65535 || prof.Host == "" || !validProfileNameRe.MatchString(prof.Name) {
			rt.Fatalf("accepted invalid profile: %+v", prof)
		}
	})
}
