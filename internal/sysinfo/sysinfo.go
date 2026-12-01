package sysinfo

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
)

const liveTTL = 1500 * time.Millisecond

type StaticInfo struct {
	Hostname    string `json:"hostname"`
	OS          string `json:"os"`
	Platform    string `json:"platform,omitempty"`
	PlatformVer string `json:"platform_version,omitempty"`
	Kernel      string `json:"kernel,omitempty"`
	Arch        string `json:"arch"`
	CPUModel    string `json:"cpu_model,omitempty"`
	Cores       int    `json:"cores"`
	Threads     int    `json:"threads"`
}

type DiskSummary struct {
	Mount   string  `json:"mount"`
	FSType  string  `json:"fs_type,omitempty"`
	Kind    string  `json:"kind,omitempty"`
	TotalGB float64 `json:"total_gb"`
	UsedGB  float64 `json:"used_gb"`
	FreeGB  float64 `json:"free_gb"`
	UsedPct float64 `json:"used_pct"`
}

type NetSummary struct {
	Name        string  `json:"name"`
	Up          bool    `json:"up"`
	IPv4        bool    `json:"ipv4"`
	IPv6        bool    `json:"ipv6"`
	RxBytes     uint64  `json:"rx_bytes"`
	TxBytes     uint64  `json:"tx_bytes"`
	RxKBps      float64 `json:"rx_kbps"`
	TxKBps      float64 `json:"tx_kbps"`
	PacketsRecv uint64  `json:"packets_recv"`
	PacketsSent uint64  `json:"packets_sent"`
	ErrIn       uint64  `json:"err_in"`
	ErrOut      uint64  `json:"err_out"`
}

type Snapshot struct {
	Static      StaticInfo    `json:"static"`
	LiveAt      time.Time     `json:"live_at"`
	CPUPct      float64       `json:"cpu_pct"`
	Load1       float64       `json:"load_1"`
	Load5       float64       `json:"load_5"`
	Load15      float64       `json:"load_15"`
	MemTotalMB  uint64        `json:"mem_total_mb"`
	MemUsedMB   uint64        `json:"mem_used_mb"`
	MemAvailMB  uint64        `json:"mem_avail_mb"`
	MemPct      float64       `json:"mem_pct"`
	SwapTotalMB uint64        `json:"swap_total_mb"`
	SwapUsedMB  uint64        `json:"swap_used_mb"`
	SwapPct     float64       `json:"swap_pct"`
	NetRxKBps   float64       `json:"net_rx_kbps"`
	NetTxKBps   float64       `json:"net_tx_kbps"`
	UptimeSec   uint64        `json:"uptime_sec"`
	Disks       []DiskSummary `json:"disks,omitempty"`
	Nets        []NetSummary  `json:"nets,omitempty"`
}

type netSample struct {
	rx uint64
	tx uint64
	at time.Time
}

type Collector struct {
	staticOnce sync.Once
	staticInfo StaticInfo

	mu       sync.Mutex
	lastLive time.Time
	cached   Snapshot
	prevNet  map[string]netSample
}

func NewCollector() *Collector {
	return &Collector{prevNet: make(map[string]netSample)}
}

// NowHeader returns the uncached host date, time, timezone, and UTC offset.
func (c *Collector) NowHeader() string {
	now := time.Now()
	return fmt.Sprintf("[HostTime: %s]", now.Format("2006-01-02 15:04:05 MST (-07:00)"))
}

func (c *Collector) Snapshot() Snapshot {
	c.staticOnce.Do(func() {
		c.staticInfo = collectStatic()
	})

	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.lastLive.IsZero() && time.Since(c.lastLive) < liveTTL {
		return c.cached
	}
	snap := c.collectLiveLocked(c.staticInfo)
	c.cached = snap
	c.lastLive = time.Now()
	return snap
}

func (c *Collector) CompactSummary() string {
	s := c.Snapshot()
	lines := []string{
		fmt.Sprintf("[HostSys static | live_at=%s]", s.LiveAt.Format("15:04:05 MST")),
		formatOSLine(s.Static),
		formatCPURAMLine(s),
	}
	if d := formatDisksLine(s.Disks); d != "" {
		lines = append(lines, d)
	}
	if n := formatNetsLine(s.Nets); n != "" {
		lines = append(lines, n)
	}
	return strings.Join(lines, "\n")
}

func collectStatic() StaticInfo {
	info := StaticInfo{OS: runtime.GOOS, Arch: runtime.GOARCH}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if h, err := host.InfoWithContext(ctx); err == nil {
		info.Hostname = h.Hostname
		info.Platform = h.Platform
		info.PlatformVer = h.PlatformVersion
		info.Kernel = h.KernelVersion
		if h.KernelArch != "" {
			info.Arch = h.KernelArch
		}
	}
	if cpus, err := cpu.InfoWithContext(ctx); err == nil && len(cpus) > 0 {
		info.CPUModel = strings.TrimSpace(cpus[0].ModelName)
	}
	if n, err := cpu.CountsWithContext(ctx, false); err == nil {
		info.Cores = n
	}
	if n, err := cpu.CountsWithContext(ctx, true); err == nil {
		info.Threads = n
	}
	return info
}

func (c *Collector) collectLiveLocked(st StaticInfo) Snapshot {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	now := time.Now()
	snap := Snapshot{Static: st, LiveAt: now}
	if pcts, err := cpu.PercentWithContext(ctx, 0, false); err == nil && len(pcts) > 0 {
		snap.CPUPct = round1Dec(pcts[0])
	}
	if avg, err := load.AvgWithContext(ctx); err == nil && avg != nil {
		snap.Load1 = round2Dec(avg.Load1)
		snap.Load5 = round2Dec(avg.Load5)
		snap.Load15 = round2Dec(avg.Load15)
	}
	collectMemory(ctx, &snap)
	if up, err := host.UptimeWithContext(ctx); err == nil {
		snap.UptimeSec = up
	}
	snap.Disks = collectDisks(ctx)
	snap.Nets, snap.NetRxKBps, snap.NetTxKBps = c.collectNetsLocked(ctx, now)
	return snap
}

func collectMemory(ctx context.Context, snap *Snapshot) {
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		snap.MemTotalMB = vm.Total / (1024 * 1024)
		snap.MemUsedMB = vm.Used / (1024 * 1024)
		snap.MemAvailMB = vm.Available / (1024 * 1024)
		snap.MemPct = round1Dec(vm.UsedPercent)
	}
	if sw, err := mem.SwapMemoryWithContext(ctx); err == nil {
		snap.SwapTotalMB = sw.Total / (1024 * 1024)
		snap.SwapUsedMB = sw.Used / (1024 * 1024)
		snap.SwapPct = round1Dec(sw.UsedPercent)
	}
}

func collectDisks(ctx context.Context) []DiskSummary {
	parts, err := disk.PartitionsWithContext(ctx, false)
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []DiskSummary
	for _, p := range parts {
		if seen[p.Mountpoint] || isVirtualFS(p.Fstype) {
			continue
		}
		u, uErr := disk.UsageWithContext(ctx, p.Mountpoint)
		if uErr != nil || u.Total == 0 {
			continue
		}
		seen[p.Mountpoint] = true
		out = append(out, DiskSummary{
			Mount:   p.Mountpoint,
			FSType:  p.Fstype,
			Kind:    detectDiskKind(p.Device),
			TotalGB: round1Dec(float64(u.Total) / (1024 * 1024 * 1024)),
			UsedGB:  round1Dec(float64(u.Used) / (1024 * 1024 * 1024)),
			FreeGB:  round1Dec(float64(u.Free) / (1024 * 1024 * 1024)),
			UsedPct: round1Dec(u.UsedPercent),
		})
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func (c *Collector) collectNetsLocked(ctx context.Context, now time.Time) ([]NetSummary, float64, float64) {
	ifaces, err := gnet.InterfacesWithContext(ctx)
	if err != nil {
		return nil, 0, 0
	}
	ioMap := loadNetIOMap(ctx)
	var out []NetSummary
	var totalRx, totalTx float64
	for _, ifc := range ifaces {
		if isLoopbackFlag(ifc.Flags) {
			continue
		}
		v4, v6 := detectIPFamilies(ifc.Addrs)
		if !v4 && !v6 {
			continue
		}
		item := NetSummary{Name: ifc.Name, Up: hasFlag(ifc.Flags, "up"), IPv4: v4, IPv6: v6}
		if stat, ok := ioMap[ifc.Name]; ok {
			rxK, txK := c.computeNetRateLocked(ifc.Name, stat.BytesRecv, stat.BytesSent, now)
			item.RxBytes, item.TxBytes = stat.BytesRecv, stat.BytesSent
			item.RxKBps, item.TxKBps = rxK, txK
			item.PacketsRecv, item.PacketsSent = stat.PacketsRecv, stat.PacketsSent
			item.ErrIn, item.ErrOut = stat.Errin, stat.Errout
			totalRx += rxK
			totalTx += txK
		}
		out = append(out, item)
		if len(out) >= 8 {
			break
		}
	}
	return out, round1Dec(totalRx), round1Dec(totalTx)
}

func loadNetIOMap(ctx context.Context) map[string]gnet.IOCountersStat {
	stats, err := gnet.IOCountersWithContext(ctx, true)
	if err != nil {
		return nil
	}
	m := make(map[string]gnet.IOCountersStat, len(stats))
	for _, s := range stats {
		m[s.Name] = s
	}
	return m
}

func (c *Collector) computeNetRateLocked(name string, rx, tx uint64, now time.Time) (float64, float64) {
	prev, ok := c.prevNet[name]
	c.prevNet[name] = netSample{rx: rx, tx: tx, at: now}
	if !ok {
		return 0, 0
	}
	dt := now.Sub(prev.at).Seconds()
	if dt <= 0.05 {
		return 0, 0
	}
	var rxK, txK float64
	if rx >= prev.rx {
		rxK = float64(rx-prev.rx) / 1024.0 / dt
	}
	if tx >= prev.tx {
		txK = float64(tx-prev.tx) / 1024.0 / dt
	}
	return round1Dec(rxK), round1Dec(txK)
}

func detectDiskKind(device string) string {
	if runtime.GOOS != "linux" || !strings.HasPrefix(device, "/dev/") {
		return ""
	}
	base := strings.TrimPrefix(device, "/dev/")
	base = strings.TrimRight(base, "0123456789")
	base = strings.TrimSuffix(base, "p")
	raw, err := os.ReadFile(filepath.Join("/sys/block", base, "queue/rotational"))
	if err != nil {
		return ""
	}
	switch strings.TrimSpace(string(raw)) {
	case "0":
		return "SSD"
	case "1":
		return "HDD"
	default:
		return ""
	}
}

func isVirtualFS(fs string) bool {
	switch strings.ToLower(fs) {
	case "tmpfs", "devtmpfs", "proc", "sysfs", "cgroup", "cgroup2", "overlay", "squashfs", "debugfs", "tracefs":
		return true
	default:
		return false
	}
}

func isLoopbackFlag(flags []string) bool { return hasFlag(flags, "loopback") }

func hasFlag(flags []string, want string) bool {
	for _, f := range flags {
		if strings.EqualFold(f, want) {
			return true
		}
	}
	return false
}

func detectIPFamilies(addrs []gnet.InterfaceAddr) (bool, bool) {
	var v4, v6 bool
	for _, a := range addrs {
		ipStr := strings.SplitN(a.Addr, "/", 2)[0]
		ip := net.ParseIP(ipStr)
		if ip == nil {
			continue
		}
		if ip.To4() != nil {
			v4 = true
		} else {
			v6 = true
		}
	}
	return v4, v6
}

func formatOSLine(st StaticInfo) string {
	distro := strings.TrimSpace(st.Platform + " " + st.PlatformVer)
	if distro == "" {
		distro = st.OS
	}
	return fmt.Sprintf("OS: %s (%s) | Kernel: %s | Arch: %s | Host: %s", distro, st.OS, st.Kernel, st.Arch, st.Hostname)
}

func formatCPURAMLine(s Snapshot) string {
	model := s.Static.CPUModel
	if model == "" {
		model = s.Static.Arch
	}
	return fmt.Sprintf("CPU: %s (%dc/%dt, %.0f%%) | RAM: %d/%d MB avail (%.0f%% used) | Up: %ds",
		model, s.Static.Cores, s.Static.Threads, s.CPUPct, s.MemAvailMB, s.MemTotalMB, s.MemPct, s.UptimeSec)
}

func formatDisksLine(disks []DiskSummary) string {
	if len(disks) == 0 {
		return ""
	}
	parts := make([]string, 0, len(disks))
	for _, d := range disks {
		kind := ""
		if d.Kind != "" {
			kind = " " + d.Kind
		}
		parts = append(parts, fmt.Sprintf("%s(%.0f/%.0fGB%s)", d.Mount, d.FreeGB, d.TotalGB, kind))
	}
	return "Disks: " + strings.Join(parts, ", ")
}

func formatNetsLine(nets []NetSummary) string {
	if len(nets) == 0 {
		return ""
	}
	parts := make([]string, 0, len(nets))
	for _, n := range nets {
		st := "down"
		if n.Up {
			st = "up"
		}
		fam := "v4"
		if n.IPv4 && n.IPv6 {
			fam = "v4/v6"
		} else if n.IPv6 {
			fam = "v6"
		}
		parts = append(parts, fmt.Sprintf("%s(%s,%s)", n.Name, st, fam))
	}
	return "Net: " + strings.Join(parts, ", ")
}

