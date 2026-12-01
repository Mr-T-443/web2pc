package netinfo

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// ListenOptions controls dual-stack binding and random port selection.
type ListenOptions struct {
	Port       int    // 0 = pick random unused port
	Bind       string // Optional explicit bind IP/host
	LAN        bool   // Expose on all LAN interfaces (IPv4 + IPv6)
	IPv4Only   bool
	IPv6Only   bool
	RandomPort bool
}

// AccessInfo enumerates all reachable dashboard URLs and the best mobile QR URL.
type AccessInfo struct {
	Port         int      `json:"port"`
	LAN          bool     `json:"lan"`
	DualStack    bool     `json:"dual_stack"`
	Hostname     string   `json:"hostname,omitempty"`
	LocalURLs    []string `json:"local_urls"`
	HostnameURLs []string `json:"hostname_urls,omitempty"`
	LANIPv4URLs  []string `json:"lan_ipv4_urls,omitempty"`
	LANIPv6URLs  []string `json:"lan_ipv6_urls,omitempty"`
	PrimaryURL   string   `json:"primary_url"`
	QRURL        string   `json:"qr_url"`
}

// Listen binds the requested port (or a random unused port) with IPv4 + IPv6 support by default.
func Listen(opts ListenOptions) (net.Listener, int, bool, error) {
	if opts.IPv4Only && opts.IPv6Only {
		return nil, 0, false, errors.New("cannot combine -ipv4-only and -ipv6-only")
	}
	if opts.RandomPort || opts.Port <= 0 {
		return listenRandom(opts)
	}
	for p := opts.Port; p < min(opts.Port+20, 65535); p++ {
		if ln, dual, err := bindPort(opts, p); err == nil {
			return ln, p, dual, nil
		}
	}
	return nil, 0, false, fmt.Errorf("no free port in range %d-%d", opts.Port, min(opts.Port+19, 65534))
}

func listenRandom(opts ListenOptions) (net.Listener, int, bool, error) {
	for range 24 {
		p := randomHighPort()
		if ln, dual, err := bindPort(opts, p); err == nil {
			return ln, p, dual, nil
		}
	}
	ln, err := net.Listen(networkFor(opts), bindAddr(opts, 0))
	if err != nil {
		return nil, 0, false, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	return ln, port, !opts.IPv4Only && !opts.IPv6Only && opts.LAN, nil
}

func bindPort(opts ListenOptions, port int) (net.Listener, bool, error) {
	if opts.Bind != "" || opts.IPv4Only || opts.IPv6Only {
		ln, err := net.Listen(networkFor(opts), bindAddr(opts, port))
		return ln, false, err
	}
	if opts.LAN {
		return bindLANDualStack(port)
	}
	return bindLoopbackDualStack(port)
}

func bindLANDualStack(port int) (net.Listener, bool, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err == nil {
		return ln, true, nil
	}
	ln4, err4 := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err4 != nil {
		return nil, false, err
	}
	return ln4, false, nil
}

func bindLoopbackDualStack(port int) (net.Listener, bool, error) {
	ln4, err4 := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	ln6, err6 := net.Listen("tcp6", fmt.Sprintf("[::1]:%d", port))
	switch {
	case err4 == nil && err6 == nil:
		return newMultiListener(ln4, ln6), true, nil
	case err4 == nil:
		return ln4, false, nil
	case err6 == nil:
		return ln6, false, nil
	default:
		return nil, false, err4
	}
}

func networkFor(opts ListenOptions) string {
	if opts.IPv4Only {
		return "tcp4"
	}
	if opts.IPv6Only {
		return "tcp6"
	}
	return "tcp"
}

func bindAddr(opts ListenOptions, port int) string {
	p := strconv.Itoa(port)
	if opts.Bind != "" {
		return net.JoinHostPort(strings.Trim(opts.Bind, "[]"), p)
	}
	if opts.LAN {
		return ":" + p
	}
	if opts.IPv6Only {
		return net.JoinHostPort("::1", p)
	}
	return net.JoinHostPort("127.0.0.1", p)
}

func randomHighPort() int {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return 10000 + int(binary.BigEndian.Uint16(b[:]))%50000
}

// DiscoverAccess detects hostname, loopback, and LAN IPv4/IPv6 URLs for the running server.
func DiscoverAccess(port int, lan, dualStack, ipv4Only, ipv6Only bool, hostOverride, qrMode string) AccessInfo {
	host := strings.TrimSpace(hostOverride)
	if host == "" {
		if h, err := os.Hostname(); err == nil {
			host = strings.TrimSpace(h)
		}
	}
	info := AccessInfo{
		Port:      port,
		LAN:       lan,
		DualStack: dualStack,
		Hostname:  host,
		LocalURLs: buildLocalURLs(port, dualStack, ipv4Only, ipv6Only),
	}
	if lan {
		info.HostnameURLs = buildHostnameURLs(host, port)
		v4s, v6s := discoverLANIPs()
		if !ipv6Only {
			info.LANIPv4URLs = formatIPURLs(v4s, port, false)
		}
		if !ipv4Only {
			info.LANIPv6URLs = formatIPURLs(v6s, port, true)
		}
	}
	info.PrimaryURL = selectPrimaryURL(info)
	info.QRURL = selectQRURL(info, qrMode)
	return info
}

func buildLocalURLs(port int, dualStack, ipv4Only, ipv6Only bool) []string {
	var urls []string
	if !ipv6Only {
		urls = append(urls, fmt.Sprintf("http://127.0.0.1:%d/", port))
	}
	if !ipv4Only && (dualStack || ipv6Only) {
		urls = append(urls, fmt.Sprintf("http://[::1]:%d/", port))
	}
	return urls
}

func buildHostnameURLs(host string, port int) []string {
	if host == "" || strings.EqualFold(host, "localhost") {
		return nil
	}
	urls := []string{fmt.Sprintf("http://%s:%d/", host, port)}
	if !strings.Contains(host, ".") {
		urls = append(urls, fmt.Sprintf("http://%s.local:%d/", host, port))
	}
	return urls
}

func discoverLANIPs() ([]netip.Addr, []netip.Addr) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, nil
	}
	var v4, v6 []netip.Addr
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		v4, v6 = collectInterfaceIPs(addrs, v4, v6)
	}
	sortIPs(v4, v6)
	return dedupeIPs(v4), dedupeIPs(v6)
}

func collectInterfaceIPs(addrs []net.Addr, v4, v6 []netip.Addr) ([]netip.Addr, []netip.Addr) {
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(ipNet.IP)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		if addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsUnspecified() {
			continue
		}
		if addr.Is4() {
			v4 = append(v4, addr)
		} else {
			v6 = append(v6, addr)
		}
	}
	return v4, v6
}

func sortIPs(v4, v6 []netip.Addr) {
	slices.SortFunc(v4, func(a, b netip.Addr) int {
		if a.IsPrivate() != b.IsPrivate() {
			if a.IsPrivate() {
				return -1
			}
			return 1
		}
		return strings.Compare(a.String(), b.String())
	})
	slices.SortFunc(v6, func(a, b netip.Addr) int {
		if a.IsPrivate() != b.IsPrivate() {
			if a.IsPrivate() {
				return -1
			}
			return 1
		}
		return strings.Compare(a.String(), b.String())
	})
}

func dedupeIPs(in []netip.Addr) []netip.Addr {
	out := make([]netip.Addr, 0, len(in))
	for _, ip := range in {
		if !slices.Contains(out, ip) {
			out = append(out, ip)
		}
	}
	return out
}

func formatIPURLs(ips []netip.Addr, port int, isV6 bool) []string {
	out := make([]string, 0, min(len(ips), 6))
	for _, ip := range ips {
		if isV6 {
			out = append(out, fmt.Sprintf("http://[%s]:%d/", ip.String(), port))
		} else {
			out = append(out, fmt.Sprintf("http://%s:%d/", ip.String(), port))
		}
		if len(out) >= 6 {
			break
		}
	}
	return out
}

func selectPrimaryURL(info AccessInfo) string {
	if info.LAN {
		if len(info.HostnameURLs) > 0 {
			return info.HostnameURLs[0]
		}
		if len(info.LANIPv4URLs) > 0 {
			return info.LANIPv4URLs[0]
		}
		if len(info.LANIPv6URLs) > 0 {
			return info.LANIPv6URLs[0]
		}
	}
	if len(info.LocalURLs) > 0 {
		return info.LocalURLs[0]
	}
	return fmt.Sprintf("http://127.0.0.1:%d/", info.Port)
}

func selectQRURL(info AccessInfo, mode string) string {
	byMode := map[string][]string{
		"hostname": info.HostnameURLs,
		"ipv4":     info.LANIPv4URLs,
		"ipv6":     info.LANIPv6URLs,
		"local":    info.LocalURLs,
	}
	if urls := byMode[strings.ToLower(strings.TrimSpace(mode))]; len(urls) > 0 {
		return urls[0]
	}
	if info.LAN {
		for _, urls := range [][]string{info.LANIPv4URLs, info.HostnameURLs, info.LANIPv6URLs} {
			if len(urls) > 0 {
				return urls[0]
			}
		}
	}
	return info.PrimaryURL
}

type acceptResult struct {
	conn net.Conn
	err  error
}

type multiListener struct {
	listeners []net.Listener
	ch        chan acceptResult
	done      chan struct{}
	once      sync.Once
}

func newMultiListener(lns ...net.Listener) net.Listener {
	ml := &multiListener{
		listeners: lns,
		ch:        make(chan acceptResult, 16),
		done:      make(chan struct{}),
	}
	for _, l := range lns {
		go ml.acceptLoop(l)
	}
	return ml
}

func (m *multiListener) acceptLoop(l net.Listener) {
	for {
		c, err := l.Accept()
		select {
		case m.ch <- acceptResult{conn: c, err: err}:
		case <-m.done:
			if c != nil {
				_ = c.Close()
			}
			return
		}
		if err != nil {
			return
		}
	}
}

func (m *multiListener) Accept() (net.Conn, error) {
	select {
	case res := <-m.ch:
		return res.conn, res.err
	case <-m.done:
		return nil, net.ErrClosed
	}
}

func (m *multiListener) Close() error {
	var firstErr error
	m.once.Do(func() {
		close(m.done)
		for _, l := range m.listeners {
			if err := l.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	})
	return firstErr
}

func (m *multiListener) Addr() net.Addr {
	return m.listeners[0].Addr()
}

