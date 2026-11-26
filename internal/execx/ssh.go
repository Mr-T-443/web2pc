package execx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

func (m *Manager) execSSH(ctx context.Context, action string, p ExecParams) (string, error) {
	client, target, err := dialSSH(ctx, p)
	if err != nil {
		return "", err
	}
	if action == "run" {
		defer client.Close()
		return runSSHOnce(ctx, client, p)
	}
	return m.startSSHShell(client, target, p.Cmd, p.WaitMs)
}

func runSSHOnce(ctx context.Context, client *ssh.Client, p ExecParams) (string, error) {
	if strings.TrimSpace(p.Cmd) == "" {
		return "", errors.New("cmd is required for one-shot SSH run")
	}
	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()

	var out ringBuffer
	sess.Stdout = &out
	sess.Stderr = &out

	done := make(chan error, 1)
	go func() { done <- sess.Run(p.Cmd) }()

	timeout := clampTimeout(p.TimeoutSec)
	select {
	case err := <-done:
		code := sshExitCode(err)
		txt := strings.TrimSpace(out.Tail(maxLogBytes))
		if txt == "" {
			txt = "(no output)"
		}
		return fmt.Sprintf("SSH exit code: %d\n\n%s", code, txt), nil
	case <-time.After(timeout):
		_ = sess.Close()
		return "", fmt.Errorf("SSH command timed out after %s", timeout)
	case <-ctx.Done():
		_ = sess.Close()
		return "", ctx.Err()
	}
}

func (m *Manager) startSSHShell(client *ssh.Client, target, initCmd string, waitMs int) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return "", err
	}
	if err := sess.RequestPty("xterm-256color", 40, 120, ssh.TerminalModes{}); err != nil {
		_ = sess.Close()
		_ = client.Close()
		return "", fmt.Errorf("request ssh pty: %w", err)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return "", err
	}
	id := fmt.Sprintf("ssh-%d", m.seq.Add(1))
	se := &sessionEntry{
		id:        id,
		kind:      "ssh",
		command:   "ssh " + target,
		host:      target,
		status:    "running",
		startedAt: time.Now(),
		stdin:     stdin,
		closer: func() {
			_ = stdin.Close()
			_ = sess.Close()
			_ = client.Close()
		},
	}
	sess.Stdout = &se.log
	sess.Stderr = &se.log
	if err := sess.Shell(); err != nil {
		_ = sess.Close()
		_ = client.Close()
		return "", err
	}
	m.registerSession(se)
	go func() {
		err := sess.Wait()
		_ = client.Close()
		m.finishSession(se, sshExitCode(err))
	}()
	if initCmd != "" {
		_, _ = io.WriteString(stdin, strings.TrimRight(initCmd, "\n")+"\n")
	}
	time.Sleep(clampWait(waitMs))
	out, _ := m.drainNew(se)
	return fmt.Sprintf("Started SSH session %s (%s)\n\n%s", id, target, out), nil
}

func dialSSH(ctx context.Context, p ExecParams) (*ssh.Client, string, error) {
	user, hostPort := parseSSHTarget(p.User, p.Host, p.Port)
	if hostPort == "" {
		return nil, "", errors.New("ssh host is required")
	}
	auths := buildSSHAuth(p.Password, p.KeyPath)
	if len(auths) == 0 {
		return nil, "", errors.New("no SSH auth method available (pass password, key_path, or ssh-agent)")
	}
	hkCallback, err := resolveHostKeyCallback(p.InsecureHostKey)
	if err != nil {
		return nil, "", err
	}
	cfg := &ssh.ClientConfig{
		User:            user,
		Auth:            auths,
		HostKeyCallback: hkCallback,
		Timeout:         15 * time.Second,
	}
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", hostPort)
	if err != nil {
		return nil, "", err
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, hostPort, cfg)
	if err != nil {
		_ = conn.Close()
		return nil, "", err
	}
	return ssh.NewClient(c, chans, reqs), user + "@" + hostPort, nil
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
	if host != "" && !strings.Contains(host, ":") {
		if port <= 0 {
			port = 22
		}
		host = fmt.Sprintf("%s:%d", host, port)
	}
	return user, host
}

func buildSSHAuth(password, keyPath string) []ssh.AuthMethod {
	var auths []ssh.AuthMethod
	if password != "" {
		auths = append(auths, ssh.Password(password))
	}
	if keyPath != "" {
		if signer, err := loadKeyFile(keyPath); err == nil {
			auths = append(auths, ssh.PublicKeys(signer))
		}
	} else {
		auths = append(auths, loadDefaultKeys()...)
	}
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if conn, err := net.Dial("unix", sock); err == nil {
			auths = append(auths, ssh.PublicKeysCallback(agent.NewClient(conn).Signers))
		}
	}
	return auths
}

func loadDefaultKeys() []ssh.AuthMethod {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	var out []ssh.AuthMethod
	for _, name := range []string{"id_ed25519", "id_rsa", "id_ecdsa"} {
		if signer, err := loadKeyFile(filepath.Join(home, ".ssh", name)); err == nil {
			out = append(out, ssh.PublicKeys(signer))
		}
	}
	return out
}

func loadKeyFile(path string) (ssh.Signer, error) {
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(raw)
}

func resolveHostKeyCallback(insecure bool) (ssh.HostKeyCallback, error) {
	if insecure {
		return ssh.InsecureIgnoreHostKey(), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("cannot locate ~/.ssh/known_hosts (pass insecure_host_key=true to override): %w", err)
	}
	khPath := filepath.Join(home, ".ssh", "known_hosts")
	if _, err := os.Stat(khPath); err != nil {
		return nil, fmt.Errorf("~/.ssh/known_hosts not found (add host key or pass insecure_host_key=true): %w", err)
	}
	return knownhosts.New(khPath)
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
