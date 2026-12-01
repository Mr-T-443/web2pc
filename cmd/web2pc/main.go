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
	"web2pc/internal/safety"
	"web2pc/internal/sysinfo"
	"web2pc/internal/telemetry"
	"web2pc/internal/tunnel"
	"web2pc/internal/webui"
)

type cliFlags struct {
	configPath             string
	port                   int
	lan                    bool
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
	flag.IntVar(&f.port, "port", 9494, "internal WebUI port (loopback by default, dual-stack with -lan)")
	flag.BoolVar(&f.lan, "lan", false, "expose WebUI dashboard on LAN (IPv4+IPv6; tunnel still blocks WebUI)")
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
	flag.BoolVar(&f.quiet, "quiet", false, "suppress stderr logs")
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
	var jailPtr *bool
	if f.jail {
		v := true
		jailPtr = &v
	}
	store, err := config.Load(config.LoadOptions{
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

	ln, actualPort, err := listenDashboard(f.port, f.lan)
	if err != nil {
		hub.Log(telemetry.LevelError, "SYS", "listen failed: %v", err)
		os.Exit(1)
	}
	runServer(f, store, hub, ln, actualPort)
}

func runServer(f cliFlags, store *config.Store, hub *telemetry.Hub, ln net.Listener, port int) {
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
	uiSrv.SetStdio(f.stdio)

	httpSrv := &http.Server{Handler: uiSrv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go uiSrv.StartTelemetryLoop(ctx)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			hub.Log(telemetry.LevelError, "HTTP", "serve error: %v", err)
		}
	}()

	tunMgr.StartAsync()
	dashURL := dashboardURL(port, f.lan)
	hub.Log(telemetry.LevelInfo, "SYS", "web2pc v%s (%s/%s) mode=%s jail=%v lan=%v cache=%dMB",
		mcpserver.ServerVersion, runtime.GOOS, runtime.GOARCH, st.Mode, st.FolderJail, f.lan, st.CacheMB)
	hub.Log(telemetry.LevelInfo, "SYS", "Project:   %s (rules=%v)", st.ProjectRoot, fsSvc.DetectInstructionFiles())
	if iniPath := store.ConfigINIPath(); iniPath != "" {
		hub.Log(telemetry.LevelInfo, "SYS", "Config:    %s", iniPath)
	}
	hub.Log(telemetry.LevelInfo, "SYS", "Dashboard: %s", dashURL)

	if !f.noOpen && !f.stdio {
		go func() {
			time.Sleep(400 * time.Millisecond)
			openBrowser(dashURL)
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

func listenDashboard(startPort int, lan bool) (net.Listener, int, error) {
	bindHost := "127.0.0.1"
	if lan {
		bindHost = ""
	}
	for p := startPort; p < startPort+20; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("%s:%d", bindHost, p))
		if err == nil {
			return ln, p, nil
		}
	}
	return nil, 0, fmt.Errorf("no free port in range %d-%d", startPort, startPort+19)
}

func dashboardURL(port int, lan bool) string {
	if lan {
		if host, err := os.Hostname(); err == nil && host != "" {
			return fmt.Sprintf("http://%s:%d/", host, port)
		}
	}
	return fmt.Sprintf("http://127.0.0.1:%d/", port)
}

func printHelp() {
	fmt.Fprintf(os.Stderr, "Usage:\n  web2pc [flags] [project_dir]\n  web2pc conf                 Open config.ini in $VISUAL / $EDITOR\n  web2pc help                 Show this help message\n\nFlags:\n")
	flag.PrintDefaults()
}

func applyINIRuntimeFlags(f *cliFlags, rt config.RuntimeFlags) {
	if !f.set["port"] && rt.Port > 0 {
		f.port = rt.Port
	}
	if !f.set["log-file"] && rt.LogFile != "" {
		f.logFile = rt.LogFile
	}
	bools := []struct {
		name string
		val  *bool
		dst  *bool
	}{
		{"lan", rt.LAN, &f.lan},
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
