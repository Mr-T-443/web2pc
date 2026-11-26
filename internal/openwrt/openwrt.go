// Package openwrt manages optional IPv4 NAT and IPv6 fw4 firewall rules on
// OpenWrt 25.12+ routers over SSH using native idempotent UCI commands.
package openwrt

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"web2pc/internal/config"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

const sshTimeout = 10 * time.Second

type Status struct {
	Enabled    bool   `json:"enabled"`
	State      string `json:"state"` // disabled | active | error | cleaned
	Host       string `json:"host,omitempty"`
	LANIPv4    string `json:"lan_ipv4,omitempty"`
	IPv6Suffix string `json:"ipv6_suffix,omitempty"`
	WANIPv4    string `json:"wan_ipv4,omitempty"`
	CGNAT      bool   `json:"cgnat,omitempty"`
	Error      string `json:"error,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

type Manager struct {
	mu     sync.RWMutex
	status Status
}

func NewManager() *Manager {
	return &Manager{status: Status{State: "disabled"}}
}

func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

func (m *Manager) setStatus(st Status) {
	st.UpdatedAt = time.Now().Format(time.RFC3339)
	m.mu.Lock()
	m.status = st
	m.mu.Unlock()
}

// Reconcile ensures firewall.web2pc_v4 (IPv4 DNAT) and firewall.web2pc_v6 (IPv6 /-64 rule)
// are configured on the OpenWrt router and reloads fw4.
func (m *Manager) Reconcile(ctx context.Context, cfg config.OpenWrtConfig, intPort int) error {
	if !cfg.Enabled {
		m.setStatus(Status{Enabled: false, State: "disabled", Host: cfg.Host})
		return nil
	}
	extPort := cfg.ExternalPort
	if extPort <= 0 {
		extPort = intPort
	}
	lanIPv4, ipv6Suffix := LocalLANAddresses(cfg.Host)
	script, err := BuildApplyScript(extPort, intPort, lanIPv4, ipv6Suffix)
	if err != nil {
		m.setStatus(Status{Enabled: true, State: "error", Host: cfg.Host, Error: err.Error()})
		return err
	}
	out, err := m.runSSH(ctx, cfg, script+"; ifconfig pppoe-wan 2>/dev/null | awk '/inet addr:/{print $2}' | cut -d: -f2")
	if err != nil {
		m.setStatus(Status{Enabled: true, State: "error", Host: cfg.Host, LANIPv4: lanIPv4, IPv6Suffix: ipv6Suffix, Error: err.Error()})
		return err
	}
	wanIP := strings.TrimSpace(out)
	cgnat := IsCGNAT(wanIP)
	m.setStatus(Status{
		Enabled: true, State: "active", Host: cfg.Host,
		LANIPv4: lanIPv4, IPv6Suffix: ipv6Suffix, WANIPv4: wanIP, CGNAT: cgnat,
	})
	return nil
}

// Cleanup removes temporary firewall.web2pc_v4 and firewall.web2pc_v6 rules and reloads fw4.
func (m *Manager) Cleanup(ctx context.Context, cfg config.OpenWrtConfig) error {
	if !cfg.Enabled || cfg.Host == "" {
		return nil
	}
	_, err := m.runSSH(ctx, cfg, BuildCleanupScript())
	if err != nil {
		m.setStatus(Status{Enabled: cfg.Enabled, State: "error", Host: cfg.Host, Error: "cleanup: " + err.Error()})
		return err
	}
	m.setStatus(Status{Enabled: false, State: "cleaned", Host: cfg.Host})
	return nil
}

// BuildApplyScript returns an idempotent OpenWrt UCI script for fw4.
func BuildApplyScript(extPort, intPort int, lanIPv4, ipv6Suffix string) (string, error) {
	if extPort < 1 || extPort > 65535 || intPort < 1 || intPort > 65535 {
		return "", fmt.Errorf("invalid port ext=%d int=%d", extPort, intPort)
	}
	if _, err := netip.ParseAddr(lanIPv4); err != nil {
		return "", fmt.Errorf("invalid LAN IPv4 %q: %w", lanIPv4, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "uci -q delete firewall.web2pc_v4 || true\n")
	fmt.Fprintf(&b, "uci set firewall.web2pc_v4=redirect\n")
	fmt.Fprintf(&b, "uci set firewall.web2pc_v4.name='Web2PC-MCP-v4'\n")
	fmt.Fprintf(&b, "uci set firewall.web2pc_v4.src='wan'\n")
	fmt.Fprintf(&b, "uci set firewall.web2pc_v4.src_dport='%d'\n", extPort)
	fmt.Fprintf(&b, "uci set firewall.web2pc_v4.dest='lan'\n")
	fmt.Fprintf(&b, "uci set firewall.web2pc_v4.dest_ip='%s'\n", lanIPv4)
	fmt.Fprintf(&b, "uci set firewall.web2pc_v4.dest_port='%d'\n", intPort)
	fmt.Fprintf(&b, "uci set firewall.web2pc_v4.proto='tcp'\n")
	fmt.Fprintf(&b, "uci set firewall.web2pc_v4.target='DNAT'\n")
	if err := appendIPv6Rule(&b, intPort, ipv6Suffix); err != nil {
		return "", err
	}
	b.WriteString("uci commit firewall && fw4 reload")
	return b.String(), nil
}

func appendIPv6Rule(b *strings.Builder, intPort int, ipv6Suffix string) error {
	if ipv6Suffix == "" {
		return nil
	}
	if _, err := netip.ParseAddr(ipv6Suffix); err != nil {
		return fmt.Errorf("invalid IPv6 suffix %q: %w", ipv6Suffix, err)
	}
	fmt.Fprintf(b, "uci -q delete firewall.web2pc_v6 || true\n")
	fmt.Fprintf(b, "uci set firewall.web2pc_v6=rule\n")
	fmt.Fprintf(b, "uci set firewall.web2pc_v6.name='Web2PC-MCP-v6'\n")
	fmt.Fprintf(b, "uci set firewall.web2pc_v6.src='wan'\n")
	fmt.Fprintf(b, "uci set firewall.web2pc_v6.dest='lan'\n")
	fmt.Fprintf(b, "uci set firewall.web2pc_v6.family='ipv6'\n")
	fmt.Fprintf(b, "uci set firewall.web2pc_v6.proto='tcp'\n")
	fmt.Fprintf(b, "uci set firewall.web2pc_v6.dest_ip='%s/-64'\n", ipv6Suffix)
	fmt.Fprintf(b, "uci set firewall.web2pc_v6.dest_port='%d'\n", intPort)
	fmt.Fprintf(b, "uci set firewall.web2pc_v6.target='ACCEPT'\n")
	return nil
}

func BuildCleanupScript() string {
	return "uci -q delete firewall.web2pc_v4 || true; uci -q delete firewall.web2pc_v6 || true; uci commit firewall && fw4 reload"
}

// LocalLANAddresses detects the host's LAN IPv4 facing the router and stable IPv6 interface suffix.
func LocalLANAddresses(routerHost string) (string, string) {
	lanV4 := detectLANIPv4(routerHost)
	v6Suffix := detectStableIPv6Suffix()
	return lanV4, v6Suffix
}

func detectLANIPv4(routerHost string) string {
	if routerHost == "" {
		routerHost = "192.168.1.1"
	}
	conn, err := net.DialTimeout("udp4", net.JoinHostPort(routerHost, "22"), 2*time.Second)
	if err == nil {
		defer conn.Close()
		if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok && ua.IP.To4() != nil {
			return ua.IP.String()
		}
	}
	return "127.0.0.1"
}

func detectStableIPv6Suffix() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if s := firstGlobalV6Suffix(ifc); s != "" {
			return s
		}
	}
	return ""
}

func firstGlobalV6Suffix(ifc net.Interface) string {
	addrs, err := ifc.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok || ipNet.IP.To4() != nil {
			continue
		}
		addr, ok := netip.AddrFromSlice(ipNet.IP.To16())
		if !ok || !addr.IsGlobalUnicast() || addr.IsPrivate() {
			continue
		}
		raw := addr.As16()
		var suffix [16]byte
		copy(suffix[8:], raw[8:])
		return netip.AddrFrom16(suffix).String()
	}
	return ""
}

// IsCGNAT reports whether an IPv4 address falls in RFC 6598 (100.64.0.0/10) or RFC 1918 private space.
func IsCGNAT(ipStr string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(ipStr))
	if err != nil || !addr.Is4() {
		return false
	}
	cgnatPrefix := netip.MustParsePrefix("100.64.0.0/10")
	return cgnatPrefix.Contains(addr) || addr.IsPrivate()
}

func (m *Manager) runSSH(ctx context.Context, cfg config.OpenWrtConfig, cmd string) (string, error) {
	auths, err := buildSSHAuth(cfg)
	if err != nil {
		return "", err
	}
	hk, err := buildHostKeyCallback(cfg.InsecureHostKey)
	if err != nil {
		return "", err
	}
	port := cfg.Port
	if port <= 0 {
		port = 22
	}
	clientCfg := &ssh.ClientConfig{
		User:            cfg.User,
		Auth:            auths,
		HostKeyCallback: hk,
		Timeout:         sshTimeout,
	}
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(port))
	d := net.Dialer{Timeout: sshTimeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", fmt.Errorf("ssh dial %s: %w", addr, err)
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, clientCfg)
	if err != nil {
		_ = conn.Close()
		return "", err
	}
	client := ssh.NewClient(c, chans, reqs)
	defer client.Close()

	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	var stdout, stderr bytes.Buffer
	sess.Stdout, sess.Stderr = &stdout, &stderr
	if err := sess.Run(cmd); err != nil {
		return stdout.String(), fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func buildSSHAuth(cfg config.OpenWrtConfig) ([]ssh.AuthMethod, error) {
	var auths []ssh.AuthMethod
	if cfg.KeyPath != "" {
		raw, err := os.ReadFile(cfg.KeyPath)
		if err != nil {
			return nil, fmt.Errorf("read router key: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(raw)
		if err != nil {
			return nil, fmt.Errorf("parse router key: %w", err)
		}
		auths = append(auths, ssh.PublicKeys(signer))
	}
	if cfg.Password != "" {
		auths = append(auths, ssh.Password(cfg.Password))
	}
	if len(auths) == 0 {
		return nil, fmt.Errorf("no router SSH password or key configured")
	}
	return auths, nil
}

func buildHostKeyCallback(insecure bool) (ssh.HostKeyCallback, error) {
	if insecure {
		return ssh.InsecureIgnoreHostKey(), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	kh := filepath.Join(home, ".ssh", "known_hosts")
	if _, err := os.Stat(kh); err != nil {
		return nil, fmt.Errorf("known_hosts missing (%s); add router key or set insecure_host_key", kh)
	}
	return knownhosts.New(kh)
}
