// Package ddns provides dual-stack public IPv4/IPv6 detection, DNS propagation
// monitoring, optional DDNS updates, and a dedicated TLS MCP listener.
package ddns

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"web2pc/internal/config"
	"web2pc/internal/openwrt"

	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/time/rate"
)

const (
	ipProbeTimeout   = 4 * time.Second
	defaultInterval  = 60 * time.Second
	maxProbeBody     = 128
	rateLimitPerSec  = 20
	rateLimitBurst   = 40
)

type State struct {
	Enabled   bool     `json:"enabled"`
	Status    string   `json:"status"` // stopped | starting | online | error
	Hostname  string   `json:"hostname,omitempty"`
	Provider  string   `json:"provider,omitempty"`
	PublicURL string   `json:"public_url,omitempty"`
	StackMode string   `json:"stack_mode,omitempty"` // dual_stack | ipv4_only | ipv6_only | none
	IPv4      string   `json:"ipv4,omitempty"`
	IPv6      string   `json:"ipv6,omitempty"`
	CGNAT     bool     `json:"cgnat,omitempty"`
	DNSStatus string   `json:"dns_status,omitempty"` // synced | propagating | unresolved
	DNSIPs    []string `json:"dns_ips,omitempty"`
	TLSMode   string   `json:"tls_mode,omitempty"`
	Error     string   `json:"error,omitempty"`
	UpdatedAt string   `json:"updated_at,omitempty"`
}

type Manager struct {
	mu       sync.RWMutex
	homeDir  string
	owrt     *openwrt.Manager
	handler  http.Handler
	onChange func(State)
	state    State
	cancel   context.CancelFunc
	srv      *http.Server
	srvs     []*http.Server
	lastV4   string
	lastV6   string
}

func NewManager(homeDir string, owrt *openwrt.Manager, publicHandler http.Handler, onChange func(State)) *Manager {
	return &Manager{
		homeDir:  homeDir,
		owrt:     owrt,
		handler:  withRateLimit(publicHandler),
		onChange: onChange,
		state:    State{Status: "stopped"},
	}
}

func (m *Manager) State() State {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.state
}

func (m *Manager) setState(st State) {
	st.UpdatedAt = time.Now().Format(time.RFC3339)
	m.mu.Lock()
	m.state = st
	cb := m.onChange
	m.mu.Unlock()
	if cb != nil {
		cb(st)
	}
}

func (m *Manager) StartAsync(cfg config.DDNSConfig, owrtCfg config.OpenWrtConfig, token string) {
	m.Stop(context.Background(), owrtCfg)
	if strings.TrimSpace(cfg.Hostname) == "" {
		m.setState(State{Enabled: true, Status: "error", Error: "ddns hostname is required"})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	m.cancel = cancel
	m.mu.Unlock()

	m.setState(State{
		Enabled:  true,
		Status:   "starting",
		Hostname: cfg.Hostname,
		Provider: cfg.Provider,
		TLSMode:  cfg.TLSMode,
	})
	go m.runLoop(ctx, cfg, owrtCfg, token)
}

func (m *Manager) Stop(ctx context.Context, owrtCfg config.OpenWrtConfig) {
	m.mu.Lock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	srv := m.srv
	srvs := m.srvs
	m.srv = nil
	m.srvs = nil
	m.lastV4 = ""
	m.lastV6 = ""
	m.mu.Unlock()

	if srv != nil {
		sCtx, c := context.WithTimeout(ctx, 3*time.Second)
		_ = srv.Shutdown(sCtx)
		c()
	}
	for _, s := range srvs {
		sCtx, c := context.WithTimeout(ctx, 3*time.Second)
		_ = s.Shutdown(sCtx)
		c()
	}
	if m.owrt != nil && owrtCfg.Enabled {
		cCtx, c := context.WithTimeout(ctx, 8*time.Second)
		_ = m.owrt.Cleanup(cCtx, owrtCfg)
		c()
	}
	m.setState(State{Enabled: false, Status: "stopped"})
}

func (m *Manager) runLoop(ctx context.Context, cfg config.DDNSConfig, owrtCfg config.OpenWrtConfig, token string) {
	if err := m.startTLSServer(ctx, cfg); err != nil {
		m.setState(State{Enabled: true, Status: "error", Hostname: cfg.Hostname, Error: err.Error()})
		return
	}
	m.reconcileOnce(ctx, cfg, owrtCfg, token)

	interval := time.Duration(cfg.CheckIntervalSec) * time.Second
	if interval < 15*time.Second {
		interval = defaultInterval
	}
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			m.reconcileOnce(ctx, cfg, owrtCfg, token)
		}
	}
}

func (m *Manager) startTLSServer(_ context.Context, cfg config.DDNSConfig) error {
	port := cfg.ListenPort
	if port <= 0 {
		port = 8443
	}
	tlsCfg, err := m.buildTLSConfig(cfg)
	if err != nil {
		return err
	}
	listeners, err := listenNonTailscale(port)
	if err != nil {
		return fmt.Errorf("listen :%d: %w", port, err)
	}
	srvs := make([]*http.Server, 0, len(listeners))
	for _, ln := range listeners {
		srv := &http.Server{
			Handler:           m.handler,
			TLSConfig:         tlsCfg,
			ReadHeaderTimeout: 10 * time.Second,
		}
		srvs = append(srvs, srv)
		go m.serveTLSListener(srv, ln)
	}
	m.mu.Lock()
	m.srvs = srvs
	m.mu.Unlock()
	return nil
}

func (m *Manager) serveTLSListener(srv *http.Server, ln net.Listener) {
	if sErr := srv.ServeTLS(ln, "", ""); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
		st := m.State()
		st.Status = "error"
		st.Error = sErr.Error()
		m.setState(st)
	}
}

func listenNonTailscale(port int) ([]net.Listener, error) {
	if ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port)); err == nil {
		return []net.Listener{ln}, nil
	} else if !strings.Contains(err.Error(), "address already in use") {
		return nil, err
	}
	addrs := nonTailscaleBindAddrs()
	var out []net.Listener
	for _, ip := range addrs {
		ln, err := net.Listen("tcp", net.JoinHostPort(ip, fmt.Sprintf("%d", port)))
		if err == nil {
			out = append(out, ln)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("bind :%d failed (address already in use on all interfaces)", port)
	}
	return out, nil
}

func nonTailscaleBindAddrs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var addrs []string
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || strings.HasPrefix(ifc.Name, "tailscale") {
			continue
		}
		addrs = append(addrs, ifaceBindAddrs(ifc)...)
	}
	return addrs
}

func ifaceBindAddrs(ifc net.Interface) []string {
	ifList, err := ifc.Addrs()
	if err != nil {
		return nil
	}
	var addrs []string
	for _, a := range ifList {
		ipNet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(ipNet.IP)
		if !ok || addr.IsLinkLocalUnicast() || netip.MustParsePrefix("100.64.0.0/10").Contains(addr) {
			continue
		}
		addrs = append(addrs, addr.Unmap().String())
	}
	return addrs
}

func (m *Manager) buildTLSConfig(cfg config.DDNSConfig) (*tls.Config, error) {
	if strings.EqualFold(cfg.TLSMode, "custom") {
		if cfg.CertFile == "" || cfg.KeyFile == "" {
			return nil, errors.New("custom TLS mode requires cert_file and key_file")
		}
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("load TLS cert/key: %w", err)
		}
		return &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		}, nil
	}
	certDir := filepath.Join(m.homeDir, "certs")
	_ = os.MkdirAll(certDir, 0o700)
	mgr := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(cfg.Hostname),
		Cache:      autocert.DirCache(certDir),
	}
	t := mgr.TLSConfig()
	t.MinVersion = tls.VersionTLS12
	return t, nil
}

func (m *Manager) reconcileOnce(ctx context.Context, cfg config.DDNSConfig, owrtCfg config.OpenWrtConfig, token string) {
	v4, v6, stackMode := DetectPublicIPs(ctx)
	errMsg, cgnat := m.syncRouterAndDDNS(ctx, cfg, owrtCfg, v4, v6)
	dnsStatus, dnsIPs := CheckDNS(ctx, cfg.Hostname, v4, v6)
	status := "online"
	if errMsg != "" {
		status = "error"
	}
	m.setState(State{
		Enabled: true, Status: status, Hostname: cfg.Hostname, Provider: cfg.Provider,
		PublicURL: formatPublicURL(cfg.Hostname, cfg.ListenPort, token),
		StackMode: stackMode, IPv4: v4, IPv6: v6, CGNAT: cgnat,
		DNSStatus: dnsStatus, DNSIPs: dnsIPs, TLSMode: cfg.TLSMode, Error: errMsg,
	})
}

func (m *Manager) syncRouterAndDDNS(ctx context.Context, cfg config.DDNSConfig, owrtCfg config.OpenWrtConfig, v4, v6 string) (string, bool) {
	cgnat := openwrt.IsCGNAT(v4)
	if m.owrt != nil && owrtCfg.Enabled {
		if err := m.owrt.Reconcile(ctx, owrtCfg, cfg.ListenPort); err != nil {
			return "openwrt: " + err.Error(), cgnat
		}
		cgnat = cgnat || m.owrt.Status().CGNAT
	}
	if v4 != m.lastV4 || v6 != m.lastV6 {
		if err := UpdateDDNS(ctx, cfg, v4, v6); err != nil {
			return "ddns update: " + err.Error(), cgnat
		}
		m.lastV4, m.lastV6 = v4, v6
	}
	return "", cgnat
}

func formatPublicURL(host string, port int, token string) string {
	if port != 443 && port > 0 {
		return fmt.Sprintf("https://%s:%d/mcp/%s", host, port, token)
	}
	return fmt.Sprintf("https://%s/mcp/%s", host, token)
}

// DetectPublicIPs probes public IPv4 and IPv6 addresses concurrently.
func DetectPublicIPs(ctx context.Context) (v4, v6, stackMode string) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		v4 = probeIP(ctx, "tcp4", []string{"https://api4.ipify.org", "https://ipv4.icanhazip.com"})
	}()
	go func() {
		defer wg.Done()
		v6 = probeIP(ctx, "tcp6", []string{"https://api6.ipify.org", "https://ipv6.icanhazip.com"})
	}()
	wg.Wait()
	switch {
	case v4 != "" && v6 != "":
		stackMode = "dual_stack"
	case v4 != "":
		stackMode = "ipv4_only"
	case v6 != "":
		stackMode = "ipv6_only"
	default:
		stackMode = "none"
	}
	return v4, v6, stackMode
}

func probeIP(ctx context.Context, network string, urls []string) string {
	d := &net.Dialer{Timeout: ipProbeTimeout}
	client := &http.Client{
		Timeout: ipProbeTimeout,
		Transport: &http.Transport{
			DialContext: func(c context.Context, _, addr string) (net.Conn, error) {
				return d.DialContext(c, network, addr)
			},
		},
	}
	for _, u := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeBody))
		_ = resp.Body.Close()
		if addr, err := netip.ParseAddr(strings.TrimSpace(string(body))); err == nil {
			return addr.String()
		}
	}
	return ""
}

// CheckDNS compares resolved A/AAAA records for hostname against live IPv4/IPv6.
func CheckDNS(ctx context.Context, hostname, liveV4, liveV6 string) (string, []string) {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", hostname)
	if err != nil || len(ips) == 0 {
		return "unresolved", nil
	}
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	if anyIPMatches(out, liveV4, liveV6) {
		return "synced", out
	}
	return "propagating", out
}

func anyIPMatches(resolved []string, liveV4, liveV6 string) bool {
	if liveV4 == "" && liveV6 == "" {
		return true
	}
	for _, s := range resolved {
		if s == liveV4 || s == liveV6 {
			return true
		}
	}
	return false
}

// UpdateDDNS pushes IP updates for built-in providers; "external" is a no-op.
func UpdateDDNS(ctx context.Context, cfg config.DDNSConfig, v4, v6 string) error {
	prov := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if prov == "" || prov == "external" || (v4 == "" && v6 == "") {
		return nil
	}
	req, err := BuildDDNSRequest(ctx, cfg, v4, v6)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("provider %s HTTP %d", prov, resp.StatusCode)
	}
	return nil
}

// BuildDDNSRequest constructs the HTTP request for supported DDNS providers.
func BuildDDNSRequest(ctx context.Context, cfg config.DDNSConfig, v4, v6 string) (*http.Request, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "dynu":
		u := fmt.Sprintf("https://api.dynu.com/nic/update?hostname=%s&myip=%s&myipv6=%s",
			url.QueryEscape(cfg.Hostname), url.QueryEscape(v4), url.QueryEscape(v6))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err == nil && cfg.Username != "" {
			req.SetBasicAuth(cfg.Username, cfg.Password)
		}
		return req, err
	case "duckdns":
		dom := strings.TrimSuffix(cfg.Hostname, ".duckdns.org")
		u := fmt.Sprintf("https://www.duckdns.org/update?domains=%s&token=%s&ip=%s&ipv6=%s",
			url.QueryEscape(dom), url.QueryEscape(cfg.Token), url.QueryEscape(v4), url.QueryEscape(v6))
		return http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	case "dyndns2":
		u := fmt.Sprintf("https://members.dyndns.org/nic/update?hostname=%s&myip=%s",
			url.QueryEscape(cfg.Hostname), url.QueryEscape(v4))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err == nil && cfg.Username != "" {
			req.SetBasicAuth(cfg.Username, cfg.Password)
		}
		return req, err
	case "custom":
		if cfg.CustomURL == "" {
			return nil, errors.New("custom_url required for custom DDNS provider")
		}
		r := strings.NewReplacer("{{host}}", url.QueryEscape(cfg.Hostname), "{{ipv4}}", url.QueryEscape(v4), "{{ipv6}}", url.QueryEscape(v6))
		return http.NewRequestWithContext(ctx, http.MethodGet, r.Replace(cfg.CustomURL), nil)
	default:
		return nil, fmt.Errorf("unsupported ddns provider %q", cfg.Provider)
	}
}

func withRateLimit(next http.Handler) http.Handler {
	if next == nil {
		return nil
	}
	var mu sync.Mutex
	limiters := make(map[string]*rate.Limiter)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || ip == "" {
			ip = r.RemoteAddr
		}
		mu.Lock()
		lim, ok := limiters[ip]
		if !ok {
			if len(limiters) > 2048 {
				clear(limiters)
			}
			lim = rate.NewLimiter(rate.Limit(rateLimitPerSec), rateLimitBurst)
			limiters[ip] = lim
		}
		mu.Unlock()
		if !lim.Allow() {
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}
