package openwrt

import (
	"strings"
	"testing"
)

func TestBuildApplyAndCleanupScripts(t *testing.T) {
	s, err := BuildApplyScript(8443, 8443, "192.168.1.50", "::1234:5678:9abc:def0")
	if err != nil {
		t.Fatalf("BuildApplyScript error: %v", err)
	}
	for _, want := range []string{
		"firewall.web2pc_v4=redirect",
		"dest_ip='192.168.1.50'",
		"src_dport='8443'",
		"firewall.web2pc_v6=rule",
		"dest_ip='::1234:5678:9abc:def0/-64'",
		"fw4 reload",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %q in script:\n%s", want, s)
		}
	}
	cl := BuildCleanupScript()
	if !strings.Contains(cl, "delete firewall.web2pc_v4") || !strings.Contains(cl, "delete firewall.web2pc_v6") {
		t.Fatalf("unexpected cleanup script: %s", cl)
	}
}

func TestBuildApplyScriptRejectsInjection(t *testing.T) {
	if _, err := BuildApplyScript(8443, 8443, "192.168.1.50; rm -rf /", ""); err == nil {
		t.Fatal("expected invalid IPv4 rejection")
	}
	if _, err := BuildApplyScript(8443, 8443, "192.168.1.50", "::1;reboot"); err == nil {
		t.Fatal("expected invalid IPv6 suffix rejection")
	}
	if _, err := BuildApplyScript(0, 8443, "192.168.1.50", ""); err == nil {
		t.Fatal("expected invalid port rejection")
	}
}

func TestIsCGNAT(t *testing.T) {
	for _, ip := range []string{"100.64.0.1", "100.127.255.254", "192.168.1.2", "10.0.0.1"} {
		if !IsCGNAT(ip) {
			t.Fatalf("expected %s to be flagged as CGNAT/private", ip)
		}
	}
	for _, ip := range []string{"117.200.10.5", "1.1.1.1"} {
		if IsCGNAT(ip) {
			t.Fatalf("expected public IP %s not to be flagged as CGNAT", ip)
		}
	}
}
