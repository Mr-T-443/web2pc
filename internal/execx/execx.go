package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aymanbagabas/go-pty"
)

const (
	maxLogBytes       = 250_000
	defaultTimeoutSec = 120
	maxTimeoutSec     = 600
)

type ExecParams struct {
	Cmd        string `json:"cmd,omitempty"`
	Action     string `json:"action,omitempty"` // run (default) | start | send | read | list | kill
	ID         string `json:"id,omitempty"`
	Input      string `json:"input,omitempty"`
	TimeoutSec int    `json:"timeout,omitempty"`
	WaitMs     int    `json:"wait_ms,omitempty"`
	PTY        *bool  `json:"pty,omitempty"`
	Dir        string `json:"dir,omitempty"`
	// Optional SSH target parameters
	Host            string `json:"host,omitempty"`
	User            string `json:"user,omitempty"`
	Port            int    `json:"port,omitempty"`
	Password        string `json:"password,omitempty"`
	KeyPath         string `json:"key_path,omitempty"`
	InsecureHostKey bool   `json:"insecure_host_key,omitempty"`
}

type SessionSnapshot struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"` // pty | pipe | ssh
	Command   string    `json:"command"`
	Host      string    `json:"host,omitempty"`
	Status    string    `json:"status"` // running | exited | stopped
	ExitCode  *int      `json:"exit_code,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

type ringBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (r *ringBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.buf = append(r.buf, p...)
	if len(r.buf) > maxLogBytes {
		r.buf = slices.Clone(r.buf[len(r.buf)-maxLogBytes:])
	}
	r.mu.Unlock()
	return len(p), nil
}

func (r *ringBuffer) ReadFrom(offset int) (string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if offset < 0 || offset > len(r.buf) {
		offset = 0
	}
	return string(r.buf[offset:]), len(r.buf)
}

func (r *ringBuffer) Tail(n int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) <= n {
		return string(r.buf)
	}
	return string(r.buf[len(r.buf)-n:])
}

type sessionEntry struct {
	mu        sync.Mutex
	id        string
	kind      string
	command   string
	host      string
	status    string
	exitCode  *int
	startedAt time.Time
	readPos   int
	log       ringBuffer
	stdin     io.WriteCloser
	closer    func()
}

type Manager struct {
	mu       sync.RWMutex
	sessions map[string]*sessionEntry
	seq      atomic.Uint64
	onChange func()
}

func NewManager(onChange func()) *Manager {
	return &Manager{
		sessions: make(map[string]*sessionEntry),
		onChange: onChange,
	}
}

func (m *Manager) Execute(ctx context.Context, p ExecParams, defaultDir string) (string, error) {
	action := strings.ToLower(strings.TrimSpace(p.Action))
	if action == "" {
		action = "run"
	}
	if p.Host != "" && (action == "run" || action == "start") {
		return m.execSSH(ctx, action, p)
	}
	return m.executeLocal(ctx, action, p, defaultDir)
}

func (m *Manager) executeLocal(ctx context.Context, action string, p ExecParams, defaultDir string) (string, error) {
	switch action {
	case "run":
		return m.runOnce(ctx, p, defaultDir)
	case "start":
		return m.startLocalSession(p, defaultDir)
	case "send":
		return m.sendToSession(p.ID, p.Input, p.WaitMs)
	case "read":
		return m.readSession(p.ID)
	case "list":
		return formatSessionList(m.List()), nil
	case "kill":
		return "Stopped " + p.ID, m.Kill(p.ID)
	default:
		return "", fmt.Errorf("unknown exec action %q (use run, start, send, read, list, kill)", action)
	}
}

func (m *Manager) runOnce(ctx context.Context, p ExecParams, defaultDir string) (string, error) {
	if strings.TrimSpace(p.Cmd) == "" {
		return "", errors.New("cmd is required")
	}
	dir := defaultDir
	if p.Dir != "" {
		dir = p.Dir
	}
	timeout := clampTimeout(p.TimeoutSec)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := shellCommand(cctx, p.Cmd, dir)
	var out ringBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return "", err
	}
	err := cmd.Wait()
	code := extractExitCode(err)
	txt := strings.TrimSpace(out.Tail(maxLogBytes))
	if cctx.Err() == context.DeadlineExceeded {
		txt += fmt.Sprintf("\n[timed out after %s]", timeout)
	}
	if txt == "" {
		txt = "(no output)"
	}
	return fmt.Sprintf("Exit code: %d\n\n%s", code, txt), nil
}

func (m *Manager) startLocalSession(p ExecParams, defaultDir string) (string, error) {
	command := strings.TrimSpace(p.Cmd)
	if command == "" {
		command = defaultInteractiveShell()
	}
	dir := defaultDir
	if p.Dir != "" {
		dir = p.Dir
	}
	usePTY := p.PTY == nil || *p.PTY
	if usePTY {
		if snap, out, err := m.startPTYSession(command, dir, p.WaitMs); err == nil {
			return fmt.Sprintf("Started PTY session %s (%s)\n\n%s", snap.ID, command, out), nil
		}
	}
	snap, out, err := m.startPipeSession(command, dir, p.WaitMs)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Started pipe session %s (%s)\n\n%s", snap.ID, command, out), nil
}

func (m *Manager) startPTYSession(command, dir string, waitMs int) (SessionSnapshot, string, error) {
	pt, err := pty.New()
	if err != nil {
		return SessionSnapshot{}, "", err
	}
	_ = pt.Resize(120, 40)
	shell, args := shellArgs(command)
	cmd := pt.Command(shell, args...)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		_ = pt.Close()
		return SessionSnapshot{}, "", err
	}

	id := fmt.Sprintf("sess-%d", m.seq.Add(1))
	se := &sessionEntry{
		id:        id,
		kind:      "pty",
		command:   command,
		status:    "running",
		startedAt: time.Now(),
		stdin:     pt,
		closer: func() {
			_ = pt.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		},
	}
	m.registerSession(se)
	go func() {
		_, _ = io.Copy(&se.log, pt)
	}()
	go func() {
		err := cmd.Wait()
		_ = pt.Close()
		m.finishSession(se, extractExitCode(err))
	}()

	time.Sleep(clampWait(waitMs))
	out, _ := m.drainNew(se)
	return se.snapshot(), out, nil
}

func (m *Manager) startPipeSession(command, dir string, waitMs int) (SessionSnapshot, string, error) {
	cmd := shellCommand(context.Background(), command, dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return SessionSnapshot{}, "", err
	}
	id := fmt.Sprintf("sess-%d", m.seq.Add(1))
	se := &sessionEntry{
		id:        id,
		kind:      "pipe",
		command:   command,
		status:    "running",
		startedAt: time.Now(),
		stdin:     stdin,
		closer: func() {
			_ = stdin.Close()
			killProcessTree(cmd)
		},
	}
	cmd.Stdout = &se.log
	cmd.Stderr = &se.log
	if err := cmd.Start(); err != nil {
		return SessionSnapshot{}, "", err
	}
	m.registerSession(se)
	go func() {
		err := cmd.Wait()
		m.finishSession(se, extractExitCode(err))
	}()
	time.Sleep(clampWait(waitMs))
	out, _ := m.drainNew(se)
	return se.snapshot(), out, nil
}

func (m *Manager) sendToSession(id, input string, waitMs int) (string, error) {
	se, err := m.lookup(id)
	if err != nil {
		return "", err
	}
	if se.stdin == nil {
		return "", fmt.Errorf("session %s does not accept stdin", id)
	}
	if input != "" {
		if _, err := io.WriteString(se.stdin, input); err != nil {
			return "", err
		}
	}
	time.Sleep(clampWait(waitMs))
	out, st := m.drainNew(se)
	return fmt.Sprintf("%s (%s)\n\n%s", id, st, out), nil
}

func (m *Manager) readSession(id string) (string, error) {
	se, err := m.lookup(id)
	if err != nil {
		return "", err
	}
	snap := se.snapshot()
	txt := se.log.Tail(12_000)
	if txt == "" {
		txt = "(no output yet)"
	}
	return fmt.Sprintf("%s [%s/%s] %s\n\n%s", snap.ID, snap.Kind, snap.Status, snap.Command, txt), nil
}

func (m *Manager) Kill(id string) error {
	se, err := m.lookup(id)
	if err != nil {
		return err
	}
	if se.closer != nil {
		se.closer()
	}
	se.mu.Lock()
	se.status = "stopped"
	se.mu.Unlock()
	m.notify()
	return nil
}

func (m *Manager) StopAll() {
	m.mu.RLock()
	list := make([]*sessionEntry, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.mu.RUnlock()
	for _, s := range list {
		if s.closer != nil {
			s.closer()
		}
	}
}

func (m *Manager) List() []SessionSnapshot {
	m.mu.RLock()
	out := make([]SessionSnapshot, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s.snapshot())
	}
	m.mu.RUnlock()
	slices.SortFunc(out, func(a, b SessionSnapshot) int { return a.StartedAt.Compare(b.StartedAt) })
	return out
}

func (m *Manager) registerSession(se *sessionEntry) {
	m.mu.Lock()
	m.sessions[se.id] = se
	m.mu.Unlock()
	m.notify()
}

func (m *Manager) finishSession(se *sessionEntry, code int) {
	se.mu.Lock()
	if se.status == "running" {
		se.status = "exited"
	}
	se.exitCode = &code
	se.mu.Unlock()
	m.notify()
}

func (m *Manager) lookup(id string) (*sessionEntry, error) {
	m.mu.RLock()
	se, ok := m.sessions[id]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown session: %s", id)
	}
	return se, nil
}

func (m *Manager) drainNew(se *sessionEntry) (string, string) {
	se.mu.Lock()
	pos := se.readPos
	status := se.status
	se.mu.Unlock()
	txt, nextPos := se.log.ReadFrom(pos)
	se.mu.Lock()
	se.readPos = nextPos
	se.mu.Unlock()
	if strings.TrimSpace(txt) == "" {
		return "(no new output)", status
	}
	return txt, status
}

func (se *sessionEntry) snapshot() SessionSnapshot {
	se.mu.Lock()
	defer se.mu.Unlock()
	return SessionSnapshot{
		ID:        se.id,
		Kind:      se.kind,
		Command:   se.command,
		Host:      se.host,
		Status:    se.status,
		ExitCode:  se.exitCode,
		StartedAt: se.startedAt,
	}
}

func (m *Manager) notify() {
	if m.onChange != nil {
		m.onChange()
	}
}

func shellArgs(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd.exe", []string{"/d", "/s", "/c", command}
	}
	return "/bin/sh", []string{"-c", command}
}

func defaultInteractiveShell() string {
	if runtime.GOOS == "windows" {
		return "cmd.exe"
	}
	return "/bin/sh"
}

func shellCommand(ctx context.Context, command, dir string) *exec.Cmd {
	bin, args := shellArgs(command)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = sanitizedEnv()
	return cmd
}

func sanitizedEnv() []string {
	raw := os.Environ()
	out := make([]string, 0, len(raw))
	for _, kv := range raw {
		if strings.HasPrefix(kv, "WEB2PC_TOKEN=") ||
			strings.HasPrefix(kv, "WEB2PC_CF_TOKEN=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if runtime.GOOS == "windows" {
		_ = exec.Command("taskkill", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F").Start()
		return
	}
	_ = cmd.Process.Kill()
}

func extractExitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func clampTimeout(sec int) time.Duration {
	if sec <= 0 {
		sec = defaultTimeoutSec
	}
	if sec > maxTimeoutSec {
		sec = maxTimeoutSec
	}
	return time.Duration(sec) * time.Second
}

func clampWait(ms int) time.Duration {
	if ms <= 0 {
		return 250 * time.Millisecond
	}
	if ms > 10_000 {
		return 10 * time.Second
	}
	return time.Duration(ms) * time.Millisecond
}

func formatSessionList(list []SessionSnapshot) string {
	if len(list) == 0 {
		return "No active or recent exec sessions."
	}
	var buf bytes.Buffer
	for _, s := range list {
		fmt.Fprintf(&buf, "%s [%s/%s] %s", s.ID, s.Kind, s.Status, s.Command)
		if s.Host != "" {
			fmt.Fprintf(&buf, " @%s", s.Host)
		}
		if s.ExitCode != nil {
			fmt.Fprintf(&buf, " (exit=%d)", *s.ExitCode)
		}
		buf.WriteByte('\n')
	}
	return buf.String()
}
