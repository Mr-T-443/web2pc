package config

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const defaultINITemplate = `# Web2PC Complete Configuration
# Place this file at ~/.web2pc/config.ini or ./config.ini (or pass -config <path>).
# Environment variables (WEB2PC_*) and CLI flags override values set here.

[server]
# Execution mode: yolo | permission | readonly
mode = yolo
# Connectivity mode: cloudflare | ddns
connectivity_mode = cloudflare
# Optional default workspace path (leave empty to use launch directory)
project_root =
folder_jail = false
cache_mb = 64
max_concurrency = 8
max_output_chars = 40000
approval_timeout_sec = 120
# log_level: trace | debug | info | warn | error
log_level = info

[cloudflare]
# Leave empty for Quick Tunnel (*.trycloudflare.com), or set Named Tunnel token
cf_token =
cf_bin =

[ddns]
# Used when connectivity_mode = ddns
hostname =
# provider: external (router-managed) | dynu | duckdns | dyndns2 | custom
provider = external
username =
password =
token =
custom_url =
# HTTPS listen port (443 recommended for Let's Encrypt autocert; 8443 for custom PEM)
listen_port = 8443
# tls_mode: autocert | custom
tls_mode = autocert
cert_file =
key_file =
check_interval_sec = 60

[openwrt]
# Optional OpenWrt 25.12+ router auto-forwarding (IPv4 DNAT + IPv6 /-64 fw4 rule)
enabled = false
host = 192.168.1.1
port = 22
user = root
password =
key_path =
external_port = 0
# Set true for local LAN router if ~/.ssh/known_hosts has an old/rotated host key
insecure_host_key = false
`

// ParseINI parses a standard INI file into map[section][key] = value.
func ParseINI(raw string) map[string]map[string]string {
	out := make(map[string]map[string]string)
	section := "server"
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		val = strings.Trim(val, `"'`)
		if out[section] == nil {
			out[section] = make(map[string]string)
		}
		out[section][key] = val
	}
	return out
}

func (s *Store) ensureAndLoadINI(explicitPath string) {
	homeINI := filepath.Join(s.homeDir, "config.ini")
	if _, err := os.Stat(homeINI); os.IsNotExist(err) {
		_ = os.WriteFile(homeINI, []byte(defaultINITemplate), 0o600)
	}
	candidates := []string{homeINI}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, "config.ini"))
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "config.ini"))
	}
	if explicitPath != "" {
		candidates = append(candidates, explicitPath)
	}
	for _, p := range candidates {
		if raw, err := os.ReadFile(p); err == nil {
			s.applyINI(ParseINI(string(raw)))
		}
	}
}

func (s *Store) applyINI(ini map[string]map[string]string) {
	if sec := ini["server"]; sec != nil {
		s.applyINIServer(sec)
	}
	if sec := ini["cloudflare"]; sec != nil {
		assignIfSet(sec, "cf_token", &s.settings.CFToken)
		assignIfSet(sec, "cf_bin", &s.settings.CFBin)
	}
	if sec := ini["ddns"]; sec != nil {
		s.applyINIDDNS(sec)
	}
	if sec := ini["openwrt"]; sec != nil {
		s.applyINIOpenWrt(sec)
	}
}

func (s *Store) applyINIServer(sec map[string]string) {
	if v := sec["mode"]; v != "" {
		if m, err := ParseMode(v); err == nil {
			s.settings.Mode = m
		}
	}
	if v := sec["connectivity_mode"]; v != "" {
		if c, err := ParseConnectivity(v); err == nil {
			s.settings.ConnectivityMode = c
		}
	}
	assignIfSet(sec, "project_root", &s.settings.ProjectRoot)
	assignBoolIfSet(sec, "folder_jail", &s.settings.FolderJail)
	assignIntIfSet(sec, "cache_mb", &s.settings.CacheMB, 1, 4096)
	assignIntIfSet(sec, "max_concurrency", &s.settings.MaxConcurrency, 1, 32)
	assignIntIfSet(sec, "max_output_chars", &s.settings.MaxOutputChars, 1000, 1000000)
	assignIntIfSet(sec, "approval_timeout_sec", &s.settings.ApprovalTimeoutSec, 5, 3600)
	if v := sec["log_level"]; v != "" && ValidLogLevel(v) {
		s.settings.LogLevel = strings.ToLower(v)
	}
}

func (s *Store) applyINIDDNS(sec map[string]string) {
	assignIfSet(sec, "hostname", &s.settings.DDNS.Hostname)
	assignIfSet(sec, "provider", &s.settings.DDNS.Provider)
	assignIfSet(sec, "username", &s.settings.DDNS.Username)
	assignIfSet(sec, "password", &s.settings.DDNS.Password)
	assignIfSet(sec, "token", &s.settings.DDNS.Token)
	assignIfSet(sec, "custom_url", &s.settings.DDNS.CustomURL)
	assignIntIfSet(sec, "listen_port", &s.settings.DDNS.ListenPort, 1, 65535)
	assignIfSet(sec, "tls_mode", &s.settings.DDNS.TLSMode)
	assignIfSet(sec, "cert_file", &s.settings.DDNS.CertFile)
	assignIfSet(sec, "key_file", &s.settings.DDNS.KeyFile)
	assignIntIfSet(sec, "check_interval_sec", &s.settings.DDNS.CheckIntervalSec, 15, 86400)
}

func (s *Store) applyINIOpenWrt(sec map[string]string) {
	assignBoolIfSet(sec, "enabled", &s.settings.OpenWrt.Enabled)
	assignIfSet(sec, "host", &s.settings.OpenWrt.Host)
	assignIntIfSet(sec, "port", &s.settings.OpenWrt.Port, 1, 65535)
	assignIfSet(sec, "user", &s.settings.OpenWrt.User)
	assignIfSet(sec, "password", &s.settings.OpenWrt.Password)
	assignIfSet(sec, "key_path", &s.settings.OpenWrt.KeyPath)
	assignIntIfSet(sec, "external_port", &s.settings.OpenWrt.ExternalPort, 1, 65535)
	assignBoolIfSet(sec, "insecure_host_key", &s.settings.OpenWrt.InsecureHostKey)
}

func assignIfSet(m map[string]string, key string, dst *string) {
	if v := strings.TrimSpace(m[key]); v != "" {
		*dst = v
	}
}

func assignBoolIfSet(m map[string]string, key string, dst *bool) {
	if v := strings.TrimSpace(m[key]); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			*dst = b
		}
	}
}

func assignIntIfSet(m map[string]string, key string, dst *int, minV, maxV int) {
	if v := strings.TrimSpace(m[key]); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dst = max(minV, min(n, maxV))
		}
	}
}
