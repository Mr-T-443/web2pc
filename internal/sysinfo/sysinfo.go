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
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
)

const liveTTL = 5 * time.Second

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
	FreeGB  float64 `json:"free_gb"`
}

type NetSummary struct {
	Name string `json:"name"`
	Up   bool   `json:"up"`
	IPv4 bool   `json:"ipv4"`
	IPv6 bool   `json:"ipv6"`
}

type Snapshot struct {
	Static     StaticInfo    `json:"static"`
	LiveAt     time.Time     `json:"live_at"`
	CPUPct     float64       `json:"cpu_pct"`
	MemTotalMB uint64        `json:"mem_total_mb"`
	MemAvailMB uint64        `json:"mem_avail_mb"`
	MemPct     float64       `json:"mem_pct"`
	UptimeSec  uint64        `json:"uptime_sec"`
	Disks      []DiskSummary `json:"disks,omitempty"`
	Nets       []NetSummary  `json:"nets,omitempty"`
}

type Collector struct {
	staticOnce sync.Once
	staticInfo StaticInfo

	mu       sync.Mutex
	lastLive time.Time
	cached   Snapshot
}

func NewCollector() *Collector {
	return &Collector{}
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
	snap := collectLive(c.staticInfo)
	c.cached = snap
	c.lastLive = time.Now()
	return snap
}

func (c *Collector) CompactSummary() string {
	s := c.Snapshot()
	var lines []string
	lines = append(lines, fmt.Sprintf("[HostSys static | live_at=%s]", s.LiveAt.Format("15:04:05 MST")))
	lines = append(lines, formatOSLine(s.Static))
	lines = append(lines, formatCPURAMLine(s))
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

func collectLive(st StaticInfo) Snapshot {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	snap := Snapshot{Static: st, LiveAt: time.Now()}
	if pcts, err := cpu.PercentWithContext(ctx, 0, false); err == nil && len(pcts) > 0 {
		snap.CPUPct = pcts[0]
	}
	if vm, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		snap.MemTotalMB = vm.Total / (1024 * 1024)
		snap.MemAvailMB = vm.Available / (1024 * 1024)
		snap.MemPct = vm.UsedPercent
	}
	if up, err := host.UptimeWithContext(ctx); err == nil {
		snap.UptimeSec = up
	}
	snap.Disks = collectDisks(ctx)
	snap.Nets = collectNets(ctx)
	return snap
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
			TotalGB: float64(u.Total) / (1024 * 1024 * 1024),
			FreeGB:  float64(u.Free) / (1024 * 1024 * 1024),
		})
		if len(out) >= 6 {
			break
		}
	}
	return out
}

func collectNets(ctx context.Context) []NetSummary {
	ifaces, err := gnet.InterfacesWithContext(ctx)
	if err != nil {
		return nil
	}
	var out []NetSummary
	for _, ifc := range ifaces {
		if isLoopbackFlag(ifc.Flags) {
			continue
		}
		v4, v6 := detectIPFamilies(ifc.Addrs)
		if !v4 && !v6 {
			continue
		}
		out = append(out, NetSummary{
			Name: ifc.Name,
			Up:   hasFlag(ifc.Flags, "up"),
			IPv4: v4,
			IPv6: v6,
		})
		if len(out) >= 6 {
			break
		}
	}
	return out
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
