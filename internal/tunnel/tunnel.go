package tunnel

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

var cfURLRe = regexp.MustCompile(`https://(?:[a-z0-9-]+\.)*trycloudflare\.com`)

const (
	minBackoff = 2 * time.Second
	maxBackoff = 30 * time.Second
)

type State struct {
	Provider  string `json:"provider"`
	Mode      string `json:"mode"` // quick | named
	Status    string `json:"status"`
	PublicURL string `json:"public_url"`
	Error     string `json:"error,omitempty"`
	Restarts  int    `json:"restarts"`
	Binary    string `json:"binary,omitempty"`
}

// Manager supervises Cloudflare Tunnel (Quick or Named) with automatic backoff restarts.
type Manager struct {
	mu       sync.RWMutex
	homeDir  string
	port     int
	cfToken  string
	cfBin    string
	state    State
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	onChange func(State)
}

func NewManager(homeDir string, port int, cfToken, cfBin string, onChange func(State)) *Manager {
	mode := "quick"
	if cfToken != "" {
		mode = "named"
	}
	return &Manager{
		homeDir: homeDir,
		port:    port,
		cfToken: cfToken,
		cfBin:   cfBin,
		state: State{
			Provider: "cloudflare",
			Mode:     mode,
			Status:   "starting",
		},
		onChange: onChange,
	}
}

func (m *Manager) State() State {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.state
}

func (m *Manager) Stop() {
	m.mu.Lock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.cmd != nil && m.cmd.Process != nil {
		_ = m.cmd.Process.Kill()
		m.cmd = nil
	}
	m.state.Status = "stopped"
	m.state.PublicURL = ""
	m.mu.Unlock()
}

func (m *Manager) StartAsync() {
	m.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	m.cancel = cancel
	m.state.Status = "starting"
	m.state.Error = ""
	m.state.PublicURL = ""
	m.mu.Unlock()
	m.notify()
	go m.supervise(ctx)
}

func (m *Manager) supervise(ctx context.Context) {
	backoff := minBackoff
	for ctx.Err() == nil {
		started := time.Now()
		err := m.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 30*time.Second {
			backoff = minBackoff
		}
		m.mu.Lock()
		m.state.Restarts++
		m.state.Status = "restarting"
		m.state.PublicURL = ""
		if err != nil {
			m.state.Error = err.Error()
		}
		m.mu.Unlock()
		m.notify()

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			backoff = min(backoff*2, maxBackoff)
		}
	}
}

func (m *Manager) runOnce(ctx context.Context) error {
	bin, err := m.resolveBinary(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.state.Binary = bin
	m.mu.Unlock()

	args := m.buildArgs()
	cmd := exec.CommandContext(ctx, bin, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start cloudflared: %w", err)
	}
	m.mu.Lock()
	m.cmd = cmd
	m.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); m.scanOutput(stdout) }()
	go func() { defer wg.Done(); m.scanOutput(stderr) }()

	err = cmd.Wait()
	wg.Wait()
	m.mu.Lock()
	if m.cmd == cmd {
		m.cmd = nil
	}
	m.mu.Unlock()
	if err != nil {
		return fmt.Errorf("cloudflared exited: %w", err)
	}
	return errors.New("cloudflared exited unexpectedly")
}

func (m *Manager) buildArgs() []string {
	if m.cfToken != "" {
		return []string{"tunnel", "--no-autoupdate", "run", "--token", m.cfToken}
	}
	return []string{"tunnel", "--no-autoupdate", "--url", fmt.Sprintf("http://127.0.0.1:%d", m.port)}
}

func (m *Manager) scanOutput(r io.Reader) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if match := cfURLRe.FindString(line); match != "" && !strings.HasPrefix(match, "https://api.") {
			m.setOnline(match)
			continue
		}
		if m.cfToken != "" && strings.Contains(line, "Registered tunnel connection") {
			m.setNamedOnline()
		}
	}
}

func (m *Manager) setOnline(u string) {
	clean := strings.TrimRight(u, "/")
	m.mu.Lock()
	changed := m.state.PublicURL != clean || m.state.Status != "online"
	m.state.PublicURL = clean
	m.state.Status = "online"
	m.state.Error = ""
	m.mu.Unlock()
	if changed {
		m.notify()
	}
}

func (m *Manager) setNamedOnline() {
	m.mu.Lock()
	changed := m.state.Status != "online"
	m.state.Status = "online"
	m.state.Error = ""
	m.mu.Unlock()
	if changed {
		m.notify()
	}
}

func (m *Manager) resolveBinary(ctx context.Context) (string, error) {
	if m.cfBin != "" {
		if _, err := os.Stat(m.cfBin); err == nil {
			return m.cfBin, nil
		}
		return "", fmt.Errorf("configured cloudflared binary not found: %s", m.cfBin)
	}
	if p, err := exec.LookPath("cloudflared"); err == nil {
		return p, nil
	}
	return m.downloadOfficialBinary(ctx)
}

func (m *Manager) downloadOfficialBinary(ctx context.Context) (string, error) {
	asset, binName, err := officialAssetForPlatform()
	if err != nil {
		return "", err
	}
	binPath := filepath.Join(m.homeDir, "bin", binName)
	if _, err := os.Stat(binPath); err == nil {
		return binPath, nil
	}
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		return "", err
	}
	dlURL := "https://github.com/cloudflare/cloudflared/releases/latest/download/" + asset
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return "", fmt.Errorf("download cloudflared (%s): %w", asset, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cloudflared download HTTP %d for %s", resp.StatusCode, asset)
	}
	tmp := binPath + ".tmp"
	if err := writeAssetFile(resp.Body, tmp, strings.HasSuffix(asset, ".tgz")); err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(tmp, 0o755)
	}
	if err := os.Rename(tmp, binPath); err != nil {
		return "", err
	}
	return binPath, nil
}

func officialAssetForPlatform() (string, string, error) {
	switch runtime.GOOS {
	case "windows":
		if runtime.GOARCH == "386" {
			return "cloudflared-windows-386.exe", "cloudflared.exe", nil
		}
		return "cloudflared-windows-amd64.exe", "cloudflared.exe", nil
	case "darwin":
		if runtime.GOARCH == "arm64" {
			return "cloudflared-darwin-arm64.tgz", "cloudflared", nil
		}
		return "cloudflared-darwin-amd64.tgz", "cloudflared", nil
	case "linux":
		return linuxAssetName(), "cloudflared", nil
	default:
		return "", "", fmt.Errorf("cloudflared not in PATH; install cloudflared via your %s/%s package manager or pass --cf-bin", runtime.GOOS, runtime.GOARCH)
	}
}

func linuxAssetName() string {
	switch runtime.GOARCH {
	case "arm64":
		return "cloudflared-linux-arm64"
	case "arm":
		return "cloudflared-linux-arm"
	case "386":
		return "cloudflared-linux-386"
	default:
		return "cloudflared-linux-amd64"
	}
}

func writeAssetFile(r io.Reader, dst string, isTGZ bool) error {
	if isTGZ {
		return extractSingleBinaryTGZ(r, dst)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		_ = os.Remove(dst)
		return err
	}
	return f.Close()
}

func extractSingleBinaryTGZ(r io.Reader, dst string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("cloudflared binary not found in archive")
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == "cloudflared" {
			f, err := os.Create(dst)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			_ = f.Close()
			return err
		}
	}
}

func (m *Manager) notify() {
	if m.onChange != nil {
		m.onChange(m.State())
	}
}
