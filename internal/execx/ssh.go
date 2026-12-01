package execx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"web2pc/internal/telemetry"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

type SSHTestResult struct {
	OK          bool   `json:"ok"`
	Target      string `json:"target"`
	Profile     string `json:"profile,omitempty"`
	DialMs      int64  `json:"dial_ms"`
	ServerVer   string `json:"server_version,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	KeyType     string `json:"key_type,omitempty"`
	HostTrusted bool   `json:"host_trusted"`
	AuthUsed    string `json:"auth_used,omitempty"`
	Error       string `json:"error,omitempty"`
}

type pooledSSH struct {
	key     string
	profile string
	target  string
	auth    string
	client  *ssh.Client
}

type sshPool struct {
	mu      sync.Mutex
	clients map[string]*pooledSSH
}

func newSSHPool() *sshPool {
	return &sshPool{clients: make(map[string]*pooledSSH)}
}

func (p *sshPool) get(key string) (*pooledSSH, bool) {
	p.mu.Lock()
	entry, ok := p.clients[key]
	p.mu.Unlock()
	if !ok {
		return nil, false
	}
	if !sshClientAlive(entry.client) {
		p.evictKey(key)
		return nil, false
	}
	return entry, true
}

func (p *sshPool) put(entry *pooledSSH) {
	p.mu.Lock()
	if old, ok := p.clients[entry.key]; ok && old.client != entry.client {
		_ = old.client.Close()
	}
	p.clients[entry.key] = entry
	p.mu.Unlock()
}

func (p *sshPool) evictKey(key string) {
	p.mu.Lock()
	if entry, ok := p.clients[key]; ok {
		_ = entry.client.Close()
		delete(p.clients, key)
	}
	p.mu.Unlock()
}

func (p *sshPool) evictProfile(profile string) {
	p.mu.Lock()
	for k, e := range p.clients {
		if strings.EqualFold(e.profile, profile) {
			_ = e.client.Close()
			delete(p.clients, k)
		}
	}
	p.mu.Unlock()
}

func (p *sshPool) closeAll() {
	p.mu.Lock()
	for k, e := range p.clients {
		_ = e.client.Close()
		delete(p.clients, k)
	}
	p.mu.Unlock()
}

func sshClientAlive(c *ssh.Client) bool {
	if c == nil {
		return false
	}
	done := make(chan bool, 1)
	go func() {
		_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
		done <- (err == nil)
	}()
	select {
	case ok := <-done:
		return ok
	case <-time.After(2 * time.Second):
		return false
	}
}

func (m *Manager) execSSH(ctx context.Context, action string, p ExecParams) (string, error) {
	if action == "run" {
		return m.runSSHPooled(ctx, p)
	}
	se, _, err := m.dialAndStartSSHShell(ctx, p, defaultTermCols, defaultTermRows, p.WaitMs)
	if err != nil {
		return "", err
	}
	if p.Cmd != "" && se.stdin != nil {
		_, _ = io.WriteString(se.stdin, strings.TrimRight(p.Cmd, "\n")+"\n")
	}
	time.Sleep(clampWait(p.WaitMs))
	out, _ := m.drainNew(se)
	return fmt.Sprintf("Started SSH session %s (%s)\n\n%s", se.id, se.host, out), nil
}

func (m *Manager) runSSHPooled(ctx context.Context, p ExecParams) (string, error) {
	if strings.TrimSpace(p.Cmd) == "" {
		return "", errors.New("cmd is required for one-shot SSH run")
	}
	entry, err := m.acquireSSHClient(ctx, p)
	if err != nil {
		return "", err
	}
	t0 := time.Now()
	sess, err := entry.client.NewSession()
	if err != nil {
		// Evict possibly stale pooled client and retry once on fresh dial.
		m.pool.evictKey(entry.key)
		entry, err = m.acquireSSHClient(ctx, p)
		if err != nil {
			return "", err
		}
		sess, err = entry.client.NewSession()
		if err != nil {
			return "", err
		}
	}
	defer sess.Close()
	out, code, err := waitSSHCommand(ctx, sess, p.Cmd, clampTimeout(p.TimeoutSec))
	if err != nil {
		m.logSSH(telemetry.LevelWarn, "cmd failed target=%s profile=%q err=%v (%dms)",
			entry.target, p.Profile, err, time.Since(t0).Milliseconds())
		return "", err
	}
	m.logSSH(telemetry.LevelInfo, "cmd target=%s profile=%q exit=%d (%dms)",
		entry.target, p.Profile, code, time.Since(t0).Milliseconds())
	return fmt.Sprintf("SSH exit code: %d\n\n%s", code, out), nil
}

func waitSSHCommand(ctx context.Context, sess *ssh.Session, cmd string, timeout time.Duration) (string, int, error) {
	var out ringBuffer
	sess.Stdout = &out
	sess.Stderr = &out
	done := make(chan error, 1)
	go func() { done <- sess.Run(cmd) }()
	select {
	case err := <-done:
		code := sshExitCode(err)
		txt := strings.TrimSpace(out.Tail(maxLogBytes))
		if txt == "" {
			txt = "(no output)"
		}
		return txt, code, nil
	case <-time.After(timeout):
		_ = sess.Close()
		return "", -1, fmt.Errorf("SSH command timed out after %s", timeout)
	case <-ctx.Done():
		_ = sess.Close()
		return "", -1, ctx.Err()
	}
}

func (m *Manager) dialAndStartSSHShell(ctx context.Context, p ExecParams, cols, rows, waitMs int) (*sessionEntry, *ssh.Client, error) {
	entry, err := m.acquireSSHClient(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	sess, err := entry.client.NewSession()
	if err != nil {
		m.pool.evictKey(entry.key)
		entry, err = m.acquireSSHClient(ctx, p)
		if err != nil {
			return nil, nil, err
		}
		sess, err = entry.client.NewSession()
		if err != nil {
			return nil, nil, err
		}
	}
	cols, rows = clampTermSize(cols, rows)
	if err := sess.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{}); err != nil {
		_ = sess.Close()
		return nil, nil, fmt.Errorf("request ssh pty: %w", err)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, nil, err
	}
	se := m.buildSSHSessionEntry(entry, p.Profile, sess, stdin)
	sess.Stdout = se
	sess.Stderr = se
	if err := sess.Shell(); err != nil {
		_ = sess.Close()
		return nil, nil, err
	}
	m.registerSession(se)
	m.logSSH(telemetry.LevelInfo, "shell open id=%s target=%s profile=%q pty=%dx%d",
		se.id, se.host, p.Profile, cols, rows)
	go func() {
		err := sess.Wait()
		code := sshExitCode(err)
		m.finishSession(se, code)
		m.logSSH(telemetry.LevelInfo, "shell closed id=%s target=%s exit=%d", se.id, se.host, code)
	}()
	_ = waitMs
	return se, entry.client, nil
}

func (m *Manager) buildSSHSessionEntry(entry *pooledSSH, profile string, sess *ssh.Session, stdin io.WriteCloser) *sessionEntry {
	id := fmt.Sprintf("ssh-%d", m.seq.Add(1))
	cmdLabel := "ssh " + entry.target
	if profile != "" {
		cmdLabel = fmt.Sprintf("ssh %s (%s)", profile, entry.target)
	}
	return &sessionEntry{
		id:        id,
		kind:      "ssh",
		profile:   profile,
		command:   cmdLabel,
		host:      entry.target,
		status:    "running",
		startedAt: time.Now(),
		stdin:     stdin,
		resizer:   func(c, r int) error { return sess.WindowChange(r, c) },
		closer: func() {
			_ = stdin.Close()
			_ = sess.Close()
		},
	}
}

func (m *Manager) acquireSSHClient(ctx context.Context, p ExecParams) (*pooledSSH, error) {
	user, hostPort := parseSSHTarget(p.User, p.Host, p.Port)
	if hostPort == "" {
		return nil, errors.New("ssh host is required")
	}
	poolKey := buildPoolKey(user, hostPort, p)
	if entry, ok := m.pool.get(poolKey); ok {
		m.logSSH(telemetry.LevelDebug, "pool hit target=%s profile=%q", entry.target, p.Profile)
		return entry, nil
	}
	t0 := time.Now()
	client, target, authLabel, err := m.dialSSHDirect(ctx, user, hostPort, p)
	if err != nil {
		m.logSSH(telemetry.LevelWarn, "dial failed target=%s@%s profile=%q err=%v (%dms)",
			user, hostPort, p.Profile, err, time.Since(t0).Milliseconds())
		return nil, err
	}
	m.logSSH(telemetry.LevelInfo, "connected target=%s profile=%q auth=[%s] (%dms)",
		target, p.Profile, authLabel, time.Since(t0).Milliseconds())
	entry := &pooledSSH{
		key:     poolKey,
		profile: p.Profile,
		target:  target,
		auth:    authLabel,
		client:  client,
	}
	m.pool.put(entry)
	return entry, nil
}

func (m *Manager) dialSSHDirect(ctx context.Context, user, hostPort string, p ExecParams) (*ssh.Client, string, string, error) {
	auths, authLabel, err := buildSSHAuth(p.Password, p.KeyPath, p.Passphrase)
	if err != nil {
		return nil, "", "", err
	}
	if len(auths) == 0 {
		return nil, "", "", errors.New("no SSH auth method available (pass password, key_path, or ssh-agent)")
	}
	hkCallback, err := m.resolveHostKeyCallback(p.InsecureHostKey)
	if err != nil {
		return nil, "", "", err
	}
	return dialWithConfig(ctx, user, hostPort, auths, authLabel, hkCallback)
}

func dialWithConfig(ctx context.Context, user, hostPort string, auths []ssh.AuthMethod, authLabel string, hk ssh.HostKeyCallback) (*ssh.Client, string, string, error) {
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            auths,
		HostKeyCallback: hk,
		Timeout:         15 * time.Second,
	}
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	conn, err := dialTCPWithFallback(ctx, dialer, hostPort)
	if err != nil {
		return nil, "", "", err
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, hostPort, cfg)
	if err != nil {
		_ = conn.Close()
		return nil, "", "", err
	}
	return ssh.NewClient(c, chans, reqs), user + "@" + hostPort, authLabel, nil
}

// TestSSH probes connectivity, authentication, server version, and host-key trust for a profile.
func (m *Manager) TestSSH(ctx context.Context, p ExecParams) SSHTestResult {
	resolved, rErr := m.resolveSSHParams(p)
	if rErr != nil {
		return SSHTestResult{Profile: p.Profile, Error: rErr.Error()}
	}
	user, hostPort := parseSSHTarget(resolved.User, resolved.Host, resolved.Port)
	res := SSHTestResult{Target: user + "@" + hostPort, Profile: resolved.Profile}
	if hostPort == "" {
		res.Error = "ssh host is required"
		return res
	}
	t0 := time.Now()
	auths, authLabel, err := buildSSHAuth(resolved.Password, resolved.KeyPath, resolved.Passphrase)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	var seenKey ssh.PublicKey
	baseHK, hkErr := m.resolveHostKeyCallback(resolved.InsecureHostKey)
	probeHK := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		seenKey = key
		if hkErr != nil {
			return hkErr
		}
		return baseHK(hostname, remote, key)
	}
	client, _, usedAuth, dialErr := dialWithConfig(ctx, user, hostPort, auths, authLabel, probeHK)
	res.DialMs = time.Since(t0).Milliseconds()
	res.AuthUsed = usedAuth
	if seenKey != nil {
		res.Fingerprint = ssh.FingerprintSHA256(seenKey)
		res.KeyType = seenKey.Type()
	}
	if dialErr != nil {
		res.Error = dialErr.Error()
		return res
	}
	defer client.Close()
	res.OK = true
	res.HostTrusted = !resolved.InsecureHostKey
	res.ServerVer = string(client.ServerVersion())
	return res
}

// TrustHostKey captures the remote SSH public key and pins it to ~/.web2pc/known_hosts.
func (m *Manager) TrustHostKey(ctx context.Context, p ExecParams) (SSHTestResult, error) {
	resolved, err := m.resolveSSHParams(p)
	if err != nil {
		return SSHTestResult{}, err
	}
	user, hostPort := parseSSHTarget(resolved.User, resolved.Host, resolved.Port)
	if hostPort == "" {
		return SSHTestResult{}, errors.New("ssh host is required")
	}
	key, serverVer, err := fetchRemoteHostKey(ctx, user, hostPort)
	if err != nil {
		return SSHTestResult{Target: user + "@" + hostPort, Error: err.Error()}, err
	}
	if err := m.appendWeb2PCKnownHost(hostPort, key); err != nil {
		return SSHTestResult{}, err
	}
	m.pool.evictProfile(resolved.Profile)
	fp := ssh.FingerprintSHA256(key)
	m.logSSH(telemetry.LevelInfo, "pinned host key host=%s type=%s fp=%s", hostPort, key.Type(), fp)
	return SSHTestResult{
		OK: true, Target: user + "@" + hostPort, Profile: resolved.Profile,
		ServerVer: serverVer, Fingerprint: fp, KeyType: key.Type(), HostTrusted: true,
	}, nil
}

func fetchRemoteHostKey(ctx context.Context, user, hostPort string) (ssh.PublicKey, string, error) {
	var captured ssh.PublicKey
	errSentinel := errors.New("captured host key")
	cfg := &ssh.ClientConfig{
		User:    user,
		Timeout: 10 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			captured = key
			return errSentinel
		},
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialTCPWithFallback(ctx, dialer, hostPort)
	if err != nil {
		return nil, "", err
	}
	defer conn.Close()
	c, _, _, err := ssh.NewClientConn(conn, hostPort, cfg)
	if c != nil {
		_ = c.Close()
	}
	if captured != nil {
		return captured, "", nil
	}
	return nil, "", err
}

func (m *Manager) appendWeb2PCKnownHost(hostPort string, key ssh.PublicKey) error {
	m.mu.RLock()
	khPath := m.knownHostsPath
	m.mu.RUnlock()
	if khPath == "" {
		return errors.New("web2pc known_hosts path is not configured")
	}
	if err := os.MkdirAll(filepath.Dir(khPath), 0o700); err != nil {
		return err
	}
	norm := knownhosts.Normalize(hostPort)
	line := knownhosts.Line([]string{norm}, key)
	raw, _ := os.ReadFile(khPath)
	kept := make([]string, 0, 16)
	for _, existing := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(existing)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) >= 3 && fields[0] == norm {
			continue
		}
		kept = append(kept, trimmed)
	}
	kept = append(kept, line)
	return os.WriteFile(khPath, []byte(strings.Join(kept, "\n")+"\n"), 0o600)
}

func dialTCPWithFallback(ctx context.Context, dialer *net.Dialer, hostPort string) (net.Conn, error) {
	conn, err := dialer.DialContext(ctx, "tcp", hostPort)
	if err == nil {
		return conn, nil
	}
	host, port, splitErr := net.SplitHostPort(hostPort)
	if splitErr != nil || !strings.HasSuffix(strings.ToLower(host), ".local") {
		return nil, err
	}
	if ip := resolveLocalNSS(ctx, host); ip != "" {
		if c2, err2 := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip, port)); err2 == nil {
			return c2, nil
		}
	}
	return nil, err
}

func resolveLocalNSS(ctx context.Context, host string) string {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, "getent", "ahosts", host).Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && net.ParseIP(fields[0]) != nil {
			return fields[0]
		}
	}
	return ""
}

func parseSSHTarget(user, host string, port int) (string, string) {
	if strings.Contains(host, "@") && user == "" {
		parts := strings.SplitN(host, "@", 2)
		user, host = parts[0], parts[1]
	}
	if user == "" {
		user = os.Getenv("USER")
		if user == "" {
			user = "root"
		}
	}
	if host != "" && !hasExplicitPort(host) {
		if port <= 0 {
			port = 22
		}
		host = net.JoinHostPort(strings.Trim(host, "[]"), fmt.Sprintf("%d", port))
	}
	return user, host
}

func hasExplicitPort(host string) bool {
	_, _, err := net.SplitHostPort(host)
	return err == nil
}

func buildPoolKey(user, hostPort string, p ExecParams) string {
	h := sha256.Sum256([]byte(p.Password + "\x00" + p.Passphrase))
	return fmt.Sprintf("%s@%s|k=%s|ins=%v|h=%s",
		user, hostPort, p.KeyPath, p.InsecureHostKey, hex.EncodeToString(h[:8]))
}

func buildSSHAuth(password, keyPath, passphrase string) ([]ssh.AuthMethod, string, error) {
	var auths []ssh.AuthMethod
	var labels []string
	if keyPath != "" {
		signer, err := loadKeyFile(keyPath, passphrase)
		if err != nil {
			return nil, "", fmt.Errorf("load key %q: %w", keyPath, err)
		}
		auths = append(auths, ssh.PublicKeys(signer))
		labels = append(labels, "key")
	} else if def := loadDefaultKeys(passphrase); len(def) > 0 {
		auths = append(auths, def...)
		labels = append(labels, "default-keys")
	}
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if conn, err := net.Dial("unix", sock); err == nil {
			auths = append(auths, ssh.PublicKeysCallback(agent.NewClient(conn).Signers))
			labels = append(labels, "agent")
		}
	}
	if password != "" {
		auths = append(auths, ssh.Password(password))
		labels = append(labels, "password")
	}
	return auths, strings.Join(labels, "+"), nil
}

func loadDefaultKeys(passphrase string) []ssh.AuthMethod {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	var out []ssh.AuthMethod
	for _, name := range []string{"id_ed25519", "id_rsa", "id_ecdsa"} {
		if signer, err := loadKeyFile(filepath.Join(home, ".ssh", name), passphrase); err == nil {
			out = append(out, ssh.PublicKeys(signer))
		}
	}
	return out
}

func loadKeyFile(path, passphrase string) (ssh.Signer, error) {
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if passphrase != "" {
		return ssh.ParsePrivateKeyWithPassphrase(raw, []byte(passphrase))
	}
	return ssh.ParsePrivateKey(raw)
}

func (m *Manager) resolveHostKeyCallback(insecure bool) (ssh.HostKeyCallback, error) {
	if insecure {
		return ssh.InsecureIgnoreHostKey(), nil
	}
	var files []string
	if home, err := os.UserHomeDir(); err == nil {
		userKH := filepath.Join(home, ".ssh", "known_hosts")
		if _, err := os.Stat(userKH); err == nil {
			files = append(files, userKH)
		}
	}
	m.mu.RLock()
	w2pKH := m.knownHostsPath
	m.mu.RUnlock()
	if w2pKH != "" {
		if _, err := os.Stat(w2pKH); err == nil {
			files = append(files, w2pKH)
		}
	}
	if len(files) == 0 {
		return nil, errors.New("no known_hosts entries found (trust host key in WebUI or enable insecure_host_key)")
	}
	return knownhosts.New(files...)
}

func sshExitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		return ee.ExitStatus()
	}
	return -1
}
