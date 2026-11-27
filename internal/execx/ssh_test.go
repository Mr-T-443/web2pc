package execx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"web2pc/internal/config"
	"web2pc/internal/telemetry"

	"golang.org/x/crypto/ssh"
)

type mockSSHServer struct {
	addr     string
	execHits atomic.Int32
	winCols  atomic.Int32
	winRows  atomic.Int32
	ln       net.Listener
}

func startMockSSHServer(t *testing.T, clientPub ssh.PublicKey, wantPass string) *mockSSHServer {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}

	srv := &mockSSHServer{}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if clientPub != nil && string(key.Marshal()) == string(clientPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("unauthorized key")
		},
		PasswordCallback: func(_ ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if wantPass != "" && string(pass) == wantPass {
				return &ssh.Permissions{}, nil
			}
			return nil, fmt.Errorf("bad password")
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.ln = ln
	srv.addr = ln.Addr().String()
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serveConn(c, cfg)
		}
	}()
	return srv
}

func (s *mockSSHServer) serveConn(conn net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		_ = conn.Close()
		return
	}
	defer sc.Close()
	go func() {
		for req := range reqs {
			if req.WantReply {
				_ = req.Reply(req.Type == "keepalive@openssh.com", nil)
			}
		}
	}()
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.handleSessionChannel(ch, reqs)
	}
}

func (s *mockSSHServer) handleSessionChannel(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	for req := range reqs {
		switch req.Type {
		case "exec":
			s.execHits.Add(1)
			cmd := ""
			if len(req.Payload) >= 4 {
				cmd = string(req.Payload[4:])
			}
			_ = req.Reply(true, nil)
			_, _ = fmt.Fprintf(ch, "mock-ran:%s\n", cmd)
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			return
		case "pty-req":
			_ = req.Reply(true, nil)
		case "window-change":
			if len(req.Payload) >= 8 {
				cols := int32(req.Payload[0])<<24 | int32(req.Payload[1])<<16 | int32(req.Payload[2])<<8 | int32(req.Payload[3])
				rows := int32(req.Payload[4])<<24 | int32(req.Payload[5])<<16 | int32(req.Payload[6])<<8 | int32(req.Payload[7])
				s.winCols.Store(cols)
				s.winRows.Store(rows)
			}
			if req.WantReply {
				_ = req.Reply(true, nil)
			}
		case "shell":
			_ = req.Reply(true, nil)
			_, _ = io.WriteString(ch, "openwrt-banner\r\n")
			go func() {
				buf := make([]byte, 512)
				for {
					n, err := ch.Read(buf)
					if n > 0 {
						_, _ = ch.Write(buf[:n])
					}
					if err != nil {
						return
					}
				}
			}()
		default:
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
		}
	}
}

func writeTestEncryptedKey(t *testing.T, passphrase string) (string, ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	if err != nil {
		_ = x509.MarshalPKCS8PrivateKey
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "id_ed25519_test")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return keyPath, sshPub
}

func TestSSHProfilePoolTrustKeyPassphraseAndStreamingShell(t *testing.T) {
	keyPath, pubKey := writeTestEncryptedKey(t, "pass123")
	srv := startMockSSHServer(t, pubKey, "")
	mgr, store, proj := setupMockSSHProfile(t, srv.addr, keyPath)

	// Strict known_hosts fails before TrustHostKey
	if tr := mgr.TestSSH(context.Background(), ExecParams{Profile: "openwrt"}); tr.OK {
		t.Fatalf("expected untrusted host rejection before pinning: %+v", tr)
	}
	pinned, err := mgr.TrustHostKey(context.Background(), ExecParams{Profile: "openwrt"})
	if err != nil || !pinned.OK || pinned.Fingerprint == "" {
		t.Fatalf("TrustHostKey failed: %+v err=%v", pinned, err)
	}
	if tr := mgr.TestSSH(context.Background(), ExecParams{Profile: "openwrt"}); !tr.OK || !tr.HostTrusted {
		t.Fatalf("expected TestSSH OK after TrustHostKey: %+v", tr)
	}
	_ = store

	assertPooledExecRuns(t, mgr, srv, proj)
	assertStreamingSSHShell(t, mgr, srv, proj)
}

func setupMockSSHProfile(t *testing.T, addr, keyPath string) (*Manager, *config.Store, string) {
	t.Helper()
	host, portStr, _ := net.SplitHostPort(addr)
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	home := t.TempDir()
	proj := t.TempDir()
	t.Setenv("WEB2PC_HOME", home)
	store, err := config.Load(config.LoadOptions{ProjectDir: proj, TokenOverride: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	err = store.UpsertSSHProfile(config.SSHProfileUpdate{SSHProfile: config.SSHProfile{
		Name: "openwrt", Host: host, Port: port, User: "root",
		KeyPath: keyPath, Passphrase: "pass123", Description: "router",
	}})
	if err != nil {
		t.Fatal(err)
	}
	hub, _ := telemetry.NewHub("debug", false, true, "")
	t.Cleanup(hub.Close)
	mgr := NewManager(nil)
	t.Cleanup(mgr.StopAll)
	mgr.ConfigureSSH(hub, filepath.Join(home, "known_hosts"), store.LookupSSHProfile)
	return mgr, store, proj
}

func assertPooledExecRuns(t *testing.T, mgr *Manager, srv *mockSSHServer, proj string) {
	t.Helper()
	for _, cmd := range []string{"uci show", "df -h"} {
		out, err := mgr.Execute(context.Background(), ExecParams{Profile: "openwrt", Cmd: cmd}, proj)
		if err != nil || !strings.Contains(out, "mock-ran:"+cmd) {
			t.Fatalf("pooled exec %q failed: out=%q err=%v", cmd, out, err)
		}
	}
	if srv.execHits.Load() != 2 {
		t.Fatalf("expected 2 exec hits, got %d", srv.execHits.Load())
	}
}

func assertStreamingSSHShell(t *testing.T, mgr *Manager, srv *mockSSHServer, proj string) {
	t.Helper()
	snap, err := mgr.StartWebSession(context.Background(), "ssh", "openwrt", proj, 100, 35)
	if err != nil || snap.Kind != "ssh" || snap.Profile != "openwrt" {
		t.Fatalf("StartWebSession SSH failed: %+v err=%v", snap, err)
	}
	replay, ch, unsub, _, err := mgr.SubscribeSession(snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()

	_ = mgr.Resize(snap.ID, 140, 48)
	if err := mgr.WriteInput(snap.ID, "ping-ws"); err != nil {
		t.Fatal(err)
	}
	waitStreamSubstring(t, replay, ch, "ping-ws")
	waitWindowSize(t, srv, 140, 48)
}

func waitWindowSize(t *testing.T, srv *mockSSHServer, wantCols, wantRows int32) {
	t.Helper()
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if srv.winCols.Load() == wantCols && srv.winRows.Load() == wantRows {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected window-change %dx%d, got %dx%d", wantCols, wantRows, srv.winCols.Load(), srv.winRows.Load())
}

func waitStreamSubstring(t *testing.T, replay []byte, ch <-chan []byte, want string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	buf := string(replay)
	for !strings.Contains(buf, want) {
		select {
		case chunk := <-ch:
			buf += string(chunk)
		case <-deadline:
			t.Fatalf("timed out waiting for %q; got %q", want, buf)
		}
	}
}
