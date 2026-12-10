package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"web2pc/internal/auth"
	"web2pc/internal/cache"
	"web2pc/internal/config"
	"web2pc/internal/execx"
	"web2pc/internal/fsops"
	"web2pc/internal/gate"
	"web2pc/internal/mcpserver"
	"web2pc/internal/netinfo"
	"web2pc/internal/safety"
	"web2pc/internal/sysinfo"
	"web2pc/internal/telemetry"
	"web2pc/internal/termui"
	"web2pc/internal/tunnel"
	"web2pc/internal/webui"
)

type cliFlags struct {
	configPath             string
	port                   int
	randomPort             bool
	bind                   string
	lan                    bool
	hostname               string
	publicURL              string
	ipv4Only               bool
	ipv6Only               bool
	noTunnel               bool
	noQR                   bool
	qrURL                  string
	showVersion            bool
	mode                   string
	jail                   bool
	cfToken                string
	cfBin                  string
	cacheMB                int
	maxConcurrency         int
	logLevel               string
	logJSON                bool
	logFile                string
	token                  string
	rotateToken            bool
	stdio                  bool
	noOpen                 bool
	quiet                  bool
	systemInstructionsFile string
	systemInstructionsText string
	set                    map[string]bool
}

func parseFlags() (cliFlags, string) {
	var f cliFlags
	flag.StringVar(&f.configPath, "config", os.Getenv("WEB2PC_CONFIG"), "optional path to config.ini")
	flag.IntVar(&f.port, "port", 0, "listen port (0 = pick random unused port)")
	flag.BoolVar(&f.randomPort, "random-port", false, "always pick a random unused port (overrides config.ini)")
	flag.StringVar(&f.bind, "bind", "", "explicit bind IP/host (default: dual-stack IPv4+IPv6)")
	flag.BoolVar(&f.lan, "lan", false, "expose WebUI on whole LAN over IPv4+IPv6 (tunnel still blocks WebUI)")
	flag.StringVar(&f.hostname, "hostname", "", "override auto-detected LAN hostname")
	flag.StringVar(&f.publicURL, "public-url", os.Getenv("WEB2PC_PUBLIC_URL"), "explicit public HTTPS base URL for Tailscale Funnel or reverse proxy")
	flag.BoolVar(&f.ipv4Only, "ipv4-only", false, "bind IPv4 only (default: IPv4+IPv6 dual-stack)")
	flag.BoolVar(&f.ipv6Only, "ipv6-only", false, "bind IPv6 only (default: IPv4+IPv6 dual-stack)")
	flag.BoolVar(&f.noTunnel, "no-tunnel", false, "disable Cloudflare tunnel (local/LAN only)")
	flag.BoolVar(&f.noQR, "no-qr", false, "do not print startup QR code box in terminal")
	flag.StringVar(&f.qrURL, "qr-url", "auto", "QR code target: auto, hostname, ipv4, ipv6, or local")
	flag.BoolVar(&f.showVersion, "version", false, "print web2pc version and exit")
	flag.StringVar(&f.mode, "mode", "", "execution mode: yolo (default), permission, or readonly")
	flag.BoolVar(&f.jail, "jail", false, "restrict file tools inside project folder")
	flag.StringVar(&f.cfToken, "cf-token", os.Getenv("WEB2PC_CF_TOKEN"), "optional Cloudflare Named Tunnel token")
	flag.StringVar(&f.cfBin, "cf-bin", os.Getenv("WEB2PC_CF_BIN"), "optional custom path to cloudflared binary")
	flag.IntVar(&f.cacheMB, "cache-mb", 0, "workspace cache memory cap in MB (default 64)")
	flag.IntVar(&f.maxConcurrency, "max-concurrency", 0, "max concurrent parallel tasks (default 8, range 1-32)")
	flag.StringVar(&f.logLevel, "log-level", "", "log level: trace, debug, info, warn, error")
	flag.BoolVar(&f.logJSON, "log-json", false, "emit JSON log lines")
	flag.StringVar(&f.logFile, "log-file", "", "optional log file path")
	flag.StringVar(&f.token, "token", os.Getenv("WEB2PC_TOKEN"), "override MCP bearer token")
	flag.BoolVar(&f.rotateToken, "rotate-token", false, "generate and persist a new MCP token")
	flag.BoolVar(&f.stdio, "stdio", false, "also serve MCP over stdin/stdout")
	flag.BoolVar(&f.noOpen, "no-open", false, "do not open dashboard in browser on startup")
	flag.BoolVar(&f.quiet, "quiet", false, "suppress stderr logs and startup banner")
	flag.StringVar(&f.systemInstructionsFile, "system-instructions-file", "", "optional system instructions file path")
	flag.StringVar(&f.systemInstructionsText, "system-instructions", "", "optional custom system instructions text")
	flag.Parse()

	f.set = make(map[string]bool)
	flag.Visit(func(fl *flag.Flag) { f.set[fl.Name] = true })

	proj := flag.Arg(0)
	if proj == "" {
		proj = os.Getenv("WEB2PC_PROJECT")
	}
	return f, proj
}

func main() {
	f, proj := parseFlags()
	if f.showVersion || proj == "version" {
		fmt.Printf("web2pc v%s (%s/%s)\n", mcpserver.ServerVersion, runtime.GOOS, runtime.GOARCH)
		return
	}
	if proj == "help" {
		printHelp()
		return
	}
	if proj == "conf" {
		if err := runConfCommand(f.configPath); err != nil {
			fmt.Fprintf(os.Stderr, "conf: %v\n", err)
			os.Exit(1)
		}
		return
	}
	store, err := loadStore(f, proj)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init config: %v\n", err)
		os.Exit(1)
	}
	applyINIRuntimeFlags(&f, store.INIRuntime())

	st := store.Get()
	hub, err := telemetry.NewHub(st.LogLevel, f.logJSON, f.quiet || f.stdio, f.logFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init logger: %v\n", err)
		os.Exit(1)
	}
	defer hub.Close()

	ln, actualPort, dual, err := netinfo.Listen(netinfo.ListenOptions{
		Port: f.port, Bind: f.bind, LAN: f.lan,
		IPv4Only: f.ipv4Only, IPv6Only: f.ipv6Only, RandomPort: f.randomPort,
	})
	if err != nil {
		hub.Log(telemetry.LevelError, "SYS", "listen failed: %v", err)
		os.Exit(1)
	}
	runServer(f, store, hub, ln, actualPort, dual)
}

func loadStore(f cliFlags, proj string) (*config.Store, error) {
	var jailPtr *bool
	if f.jail {
		v := true
		jailPtr = &v
	}
	return config.Load(config.LoadOptions{
		ConfigPath:             f.configPath,
		ProjectDir:             proj,
		ModeOverride:           f.mode,
		TokenOverride:          f.token,
		RotateToken:            f.rotateToken,
		FolderJail:             jailPtr,
		CacheMB:                f.cacheMB,
		MaxConcurrency:         f.maxConcurrency,
		LogLevel:               f.logLevel,
		CFToken:                f.cfToken,
		CFBin:                  f.cfBin,
		SystemInstructionsFile: f.systemInstructionsFile,
		SystemInstructionsText: f.systemInstructionsText,
	})
}

func runServer(f cliFlags, store *config.Store, hub *telemetry.Hub, ln net.Listener, port int, dual bool) {
	st := store.Get()
	var wsCache *cache.WorkspaceCache
	wsCache = cache.New(st.CacheMB, func(n int) {
		hub.Log(telemetry.LevelDebug, "CACH", "fsnotify auto-invalidated %d item(s)", n)
		hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: wsCache.Stats()})
	})
	_ = wsCache.StartWatcher(st.ProjectRoot)
	defer wsCache.StopWatcher()
	go wsCache.RefreshAll(st.ProjectRoot, true)

	store.SetOnChange(func(_ config.Settings) {
		hub.Broadcast(telemetry.Event{Type: "state", Data: map[string]bool{"ok": true}})
	})

	gateMgr := gate.NewManager(hub)
	execMgr := execx.NewManager(func() {
		hub.Broadcast(telemetry.Event{Type: "execs_changed", Data: map[string]bool{"ok": true}})
	})
	execMgr.ConfigureSSH(hub, filepath.Join(store.HomeDir(), "known_hosts"), store.LookupSSHProfile)
	tunMgr := tunnel.NewManager(store.HomeDir(), port, st.CFToken, st.CFBin, func(ts tunnel.State) {
		if ts.PublicURL != "" {
			hub.Log(telemetry.LevelInfo, "TUN", "MCP URL: %s/mcp/%s", ts.PublicURL, store.Token())
		} else if ts.Error != "" {
			hub.Log(telemetry.LevelWarn, "TUN", "Cloudflare tunnel %s: %s", ts.Status, ts.Error)
		}
		hub.Broadcast(telemetry.Event{Type: "tunnel_changed", Data: ts})
	})

	access := netinfo.DiscoverAccess(port, f.lan, dual, f.ipv4Only, f.ipv6Only, f.hostname, f.qrURL)
	var uiSrv *webui.Server
	authMgr := auth.NewManager(store.HomeDir(), store.Token(), func(r *http.Request) string {
		if uiSrv != nil {
			return uiSrv.BaseURL(r)
		}
		return fmt.Sprintf("http://127.0.0.1:%d", port)
	})
	fsSvc := fsops.NewService(store, wsCache)
	safetyEval := safety.NewEvaluator(store.HomeDir(), st.Safety)
	sysCol := sysinfo.NewCollector()
	mcpSrv := mcpserver.New(store, hub, wsCache, fsSvc, execMgr, gateMgr, authMgr, safetyEval, sysCol)
	uiSrv = webui.NewServer(port, store, hub, wsCache, gateMgr, execMgr, tunMgr, authMgr, mcpSrv, safetyEval, sysCol)
	uiSrv.SetLAN(f.lan)
	uiSrv.SetPublicURL(f.publicURL)
	uiSrv.SetStdio(f.stdio)
	uiSrv.SetAccess(access)

	httpSrv := &http.Server{Handler: uiSrv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go uiSrv.StartTelemetryLoop(ctx)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			hub.Log(telemetry.LevelError, "HTTP", "serve error: %v", err)
		}
	}()

	if !f.noTunnel {
		tunMgr.StartAsync()
	} else {
		tunMgr.Stop()
	}
	logStartup(f, st, store, fsSvc, hub, access)

	if !f.noOpen && !f.stdio {
		go func() {
			time.Sleep(400 * time.Millisecond)
			openBrowser(access.PrimaryURL)
		}()
	}
	if f.stdio {
		if err := mcpSrv.ServeStdio(ctx); err != nil && !errors.Is(err, context.Canceled) {
			hub.Log(telemetry.LevelWarn, "STDIO", "closed: %v", err)
		}
	} else {
		<-ctx.Done()
	}

	hub.Log(telemetry.LevelInfo, "SYS", "Shutting down...")
	tunMgr.Stop()
	execMgr.StopAll()
	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
}

func logStartup(f cliFlags, st config.Settings, store *config.Store, fsSvc *fsops.Service, hub *telemetry.Hub, access netinfo.AccessInfo) {
	if !f.quiet && !f.stdio && !f.logJSON {
		termui.PrintBanner(os.Stderr, termui.BannerData{
			Version:    mcpserver.ServerVersion,
			Platform:   runtime.GOOS + "/" + runtime.GOARCH,
			Mode:       string(st.Mode),
			Project:    st.ProjectRoot,
			ConfigPath: store.ConfigINIPath(),
			NoTunnel:   f.noTunnel,
			ShowQR:     !f.noQR,
			Access:     access,
		})
	}
	hub.Log(telemetry.LevelInfo, "SYS", "web2pc v%s (%s/%s) mode=%s port=%d lan=%v dual_stack=%v cache=%dMB",
		mcpserver.ServerVersion, runtime.GOOS, runtime.GOARCH, st.Mode, access.Port, f.lan, access.DualStack, st.CacheMB)
	hub.Log(telemetry.LevelInfo, "SYS", "Project:   %s (rules=%v)", st.ProjectRoot, fsSvc.DetectInstructionFiles())
	hub.Log(telemetry.LevelInfo, "SYS", "Dashboard: %s", access.PrimaryURL)
	if pub := strings.TrimRight(strings.TrimSpace(f.publicURL), "/"); pub != "" {
		hub.Log(telemetry.LevelInfo, "TUN", "Public MCP URL: %s/mcp/%s", pub, store.Token())
	}
}

func printHelp() {
	fmt.Fprintf(os.Stderr, "Usage:\n  web2pc [flags] [project_dir]\n  web2pc conf                 Open config.ini in $VISUAL / $EDITOR\n  web2pc version              Print version\n  web2pc help                 Show this help message\n\nExamples:\n  web2pc .                    Random free port, dual-stack IPv4+IPv6 loopback\n  web2pc -lan .               Expose WebUI on whole LAN (IPv4+IPv6+hostname+QR)\n  web2pc -lan -port 9494 .    Pin port 9494 on whole LAN\n  web2pc -lan -no-tunnel .    LAN-only without Cloudflare Tunnel\n\nFlags:\n")
	flag.PrintDefaults()
}

func applyINIRuntimeFlags(f *cliFlags, rt config.RuntimeFlags) {
	if !f.set["port"] && !f.randomPort && rt.Port > 0 {
		f.port = rt.Port
	}
	for _, s := range []struct {
		name string
		val  string
		dst  *string
	}{
		{"bind", rt.Bind, &f.bind},
		{"hostname", rt.Hostname, &f.hostname},
		{"public-url", rt.PublicURL, &f.publicURL},
		{"log-file", rt.LogFile, &f.logFile},
	} {
		if !f.set[s.name] && s.val != "" {
			*s.dst = s.val
		}
	}
	bools := []struct {
		name string
		val  *bool
		dst  *bool
	}{
		{"random-port", rt.RandomPort, &f.randomPort},
		{"lan", rt.LAN, &f.lan},
		{"ipv4-only", rt.IPv4Only, &f.ipv4Only},
		{"ipv6-only", rt.IPv6Only, &f.ipv6Only},
		{"no-tunnel", rt.NoTunnel, &f.noTunnel},
		{"no-qr", rt.NoQR, &f.noQR},
		{"log-json", rt.LogJSON, &f.logJSON},
		{"quiet", rt.Quiet, &f.quiet},
		{"no-open", rt.NoOpen, &f.noOpen},
		{"stdio", rt.Stdio, &f.stdio},
	}
	for _, b := range bools {
		if !f.set[b.name] && b.val != nil {
			*b.dst = *b.val
		}
	}
}

func runConfCommand(explicit string) error {
	path, err := config.EnsureConfigINI(explicit)
	if err != nil {
		return err
	}
	bin, args := resolveDefaultEditor()
	fmt.Fprintf(os.Stderr, "Opening %s with %s\n", path, bin)
	cmd := exec.Command(bin, append(args, path)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func resolveDefaultEditor() (string, []string) {
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if fields := strings.Fields(os.Getenv(env)); len(fields) > 0 {
			return fields[0], fields[1:]
		}
	}
	if runtime.GOOS == "windows" {
		return "notepad.exe", nil
	}
	for _, cand := range []string{"nano", "vim", "vi"} {
		if p, err := exec.LookPath(cand); err == nil {
			return p, nil
		}
	}
	return "vi", nil
}

func openBrowser(u string) {
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("cmd", "/c", "start", "", u).Start()
	case "darwin":
		_ = exec.Command("open", u).Start()
	default:
		_ = exec.Command("xdg-open", u).Start()
	}
}

