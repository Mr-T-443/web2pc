package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseAndLoadConfigINI(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("WEB2PC_HOME", home)

	iniPath := filepath.Join(t.TempDir(), "custom.ini")
	content := `
[server]
mode = permission
connectivity_mode = ddns
max_concurrency = 12

[ddns]
hostname = pbt-gameserver.freeddns.org
provider = external
listen_port = 443
tls_mode = autocert

[openwrt]
enabled = true
host = 192.168.1.1
user = root
insecure_host_key = true
`
	if err := os.WriteFile(iniPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Load(LoadOptions{ProjectDir: proj, ConfigPath: iniPath})
	if err != nil {
		t.Fatalf("Load error: %v", err)
	}
	assertINISettings(t, st.Get(), home)
}

func assertINISettings(t *testing.T, got Settings, home string) {
	t.Helper()
	if got.Mode != ModePermission || got.ConnectivityMode != ConnectivityDDNS {
		t.Fatalf("unexpected mode/connectivity: %+v", got)
	}
	if got.MaxConcurrency != 12 || got.DDNS.Hostname != "pbt-gameserver.freeddns.org" {
		t.Fatalf("unexpected concurrency/hostname: %d %s", got.MaxConcurrency, got.DDNS.Hostname)
	}
	if got.DDNS.ListenPort != 443 || !got.OpenWrt.Enabled || !got.OpenWrt.InsecureHostKey {
		t.Fatalf("unexpected ddns/openwrt settings: %+v %+v", got.DDNS, got.OpenWrt)
	}
	if _, err := os.Stat(filepath.Join(home, "config.ini")); err != nil {
		t.Fatalf("expected default config.ini created in homeDir: %v", err)
	}
}
