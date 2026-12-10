package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// RuntimeFlags holds CLI-equivalent startup options configurable via config.ini.
type RuntimeFlags struct {
	Port       int
	RandomPort *bool
	Bind       string
	Hostname   string
	PublicURL  string
	LAN        *bool
	IPv4Only   *bool
	IPv6Only   *bool
	NoTunnel   *bool
	NoQR       *bool
	LogJSON    *bool
	LogFile    string
	Quiet      *bool
	NoOpen     *bool
	Stdio      *bool
}

type iniSectionMap map[string]map[string]string

func resolveConfigINIPath(explicit, homeDir string) (string, bool, error) {
	if p := strings.TrimSpace(explicit); p != "" {
		resolved := expandHome(p)
		if _, err := os.Stat(resolved); err != nil {
			return "", false, fmt.Errorf("config file %q: %w", p, err)
		}
		return resolved, true, nil
	}
	for _, cand := range []string{"config.ini", filepath.Join(homeDir, "config.ini")} {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, true, nil
		}
	}
	return "", false, nil
}

func (s *Store) loadINIFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config %q: %w", path, err)
	}
	sections, err := parseINI(string(raw))
	if err != nil {
		return fmt.Errorf("parse config %q: %w", path, err)
	}
	return s.applyINISections(sections)
}

func parseINI(src string) (iniSectionMap, error) {
	out := make(iniSectionMap)
	section := ""
	for i, rawLine := range strings.Split(src, "\n") {
		line := stripINIComment(strings.TrimSpace(rawLine))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("line %d: unclosed section header", i+1)
			}
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			if section == "" {
				return nil, fmt.Errorf("line %d: empty section header", i+1)
			}
			if _, ok := out[section]; !ok {
				out[section] = make(map[string]string)
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: expected key = value", i+1)
		}
		key := strings.ToLower(strings.TrimSpace(k))
		if key == "" {
			return nil, fmt.Errorf("line %d: empty key", i+1)
		}
		if _, exists := out[section]; !exists {
			out[section] = make(map[string]string)
		}
		out[section][key] = unquoteINIValue(strings.TrimSpace(v))
	}
	return out, nil
}

func stripINIComment(line string) string {
	var inSingle, inDouble, escaped bool
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inDouble {
			escaped = true
			continue
		}
		if updateQuoteState(c, &inSingle, &inDouble) {
			continue
		}
		if (c == '#' || c == ';') && !inSingle && !inDouble {
			return strings.TrimSpace(line[:i])
		}
	}
	return line
}

func updateQuoteState(c byte, inSingle, inDouble *bool) bool {
	if c == '"' && !*inSingle {
		*inDouble = !*inDouble
		return true
	}
	if c == '\'' && !*inDouble {
		*inSingle = !*inSingle
		return true
	}
	return false
}

func unquoteINIValue(v string) string {
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		inner := v[1 : len(v)-1]
		if v[0] == '"' {
			inner = strings.ReplaceAll(inner, `\n`, "\n")
			inner = strings.ReplaceAll(inner, `\"`, `"`)
		}
		return inner
	}
	return strings.ReplaceAll(v, `\n`, "\n")
}

func (s *Store) applyINISections(sec iniSectionMap) error {
	if err := s.applyINIServer(sec["server"]); err != nil {
		return err
	}
	if err := s.applyINISecurity(sec["security"]); err != nil {
		return err
	}
	s.applyINITunnel(sec["tunnel"])
	s.applyINIInstructions(sec["instructions"])
	if err := s.applyINISafety(sec["safety"]); err != nil {
		return err
	}
	return s.applyINISSHProfiles(sec)
}

func (s *Store) applyINIServer(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	if v := kv["mode"]; v != "" {
		m, err := ParseMode(v)
		if err != nil {
			return err
		}
		s.settings.Mode = m
	}
	if v := kv["project_root"]; v != "" {
		s.settings.ProjectRoot = v
	}
	if v := kv["log_level"]; v != "" {
		if !ValidLogLevel(v) {
			return fmt.Errorf("invalid log_level %q", v)
		}
		s.settings.LogLevel = strings.ToLower(v)
	}
	return s.applyINIServerNumbers(kv)
}

func (s *Store) applyINIServerNumbers(kv map[string]string) error {
	if err := parseINIOptionalInt(kv["port"], &s.iniRuntime.Port); err != nil {
		return fmt.Errorf("server.port: %w", err)
	}
	if err := parseINIOptionalInt(kv["cache_mb"], &s.settings.CacheMB); err != nil {
		return fmt.Errorf("server.cache_mb: %w", err)
	}
	if err := parseINIOptionalInt(kv["max_concurrency"], &s.settings.MaxConcurrency); err != nil {
		return fmt.Errorf("server.max_concurrency: %w", err)
	}
	if err := parseINIOptionalInt64(kv["max_file_size_bytes"], &s.settings.MaxFileSizeBytes); err != nil {
		return fmt.Errorf("server.max_file_size_bytes: %w", err)
	}
	if err := parseINIOptionalInt(kv["max_output_chars"], &s.settings.MaxOutputChars); err != nil {
		return fmt.Errorf("server.max_output_chars: %w", err)
	}
	if err := parseINIOptionalInt(kv["approval_timeout_sec"], &s.settings.ApprovalTimeoutSec); err != nil {
		return fmt.Errorf("server.approval_timeout_sec: %w", err)
	}
	s.settings.MaxConcurrency = max(1, min(s.settings.MaxConcurrency, 32))
	s.iniRuntime.LogFile = kv["log_file"]
	s.iniRuntime.Bind = strings.TrimSpace(kv["bind"])
	s.iniRuntime.Hostname = strings.TrimSpace(kv["hostname"])
	s.iniRuntime.PublicURL = strings.TrimSpace(kv["public_url"])
	return applyINIRuntimeBools(kv, &s.iniRuntime)
}

func applyINIRuntimeBools(kv map[string]string, rt *RuntimeFlags) error {
	pairs := []struct {
		key string
		dst **bool
	}{
		{"random_port", &rt.RandomPort},
		{"lan", &rt.LAN},
		{"ipv4_only", &rt.IPv4Only},
		{"ipv6_only", &rt.IPv6Only},
		{"no_tunnel", &rt.NoTunnel},
		{"no_qr", &rt.NoQR},
		{"log_json", &rt.LogJSON},
		{"quiet", &rt.Quiet},
		{"no_open", &rt.NoOpen},
		{"stdio", &rt.Stdio},
	}
	for _, p := range pairs {
		if err := parseINIOptionalBoolPtr(kv[p.key], p.dst); err != nil {
			return fmt.Errorf("server.%s: %w", p.key, err)
		}
	}
	return nil
}

func (s *Store) applyINISecurity(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	if err := parseINIOptionalBool(kv["folder_jail"], &s.settings.FolderJail); err != nil {
		return fmt.Errorf("security.folder_jail: %w", err)
	}
	if tok := resolveINIEnv(kv["token"], kv["token_env"]); tok != "" {
		s.iniToken = tok
	}
	return nil
}

func (s *Store) applyINITunnel(kv map[string]string) {
	if len(kv) == 0 {
		return
	}
	if tok := resolveINIEnv(kv["cf_token"], kv["cf_token_env"]); tok != "" {
		s.settings.CFToken = tok
	}
	if bin := kv["cf_bin"]; bin != "" {
		s.settings.CFBin = bin
	}
}

func (s *Store) applyINIInstructions(kv map[string]string) {
	if len(kv) == 0 {
		return
	}
	if f, ok := kv["file"]; ok {
		s.settings.SystemInstructionsFile = strings.TrimSpace(f)
	}
	if t, ok := kv["text"]; ok {
		s.settings.SystemInstructionsText = t
	}
}

func (s *Store) applyINISafety(kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	pairs := []struct {
		key string
		dst *bool
	}{
		{"enabled", &s.settings.Safety.Enabled},
		{"block_destructive", &s.settings.Safety.BlockDestructive},
		{"block_system_paths", &s.settings.Safety.BlockSystemPaths},
		{"block_credentials", &s.settings.Safety.BlockCredentials},
		{"escalate_high_risk", &s.settings.Safety.EscalateHighRisk},
		{"strict_git", &s.settings.Safety.StrictGit},
	}
	for _, p := range pairs {
		if err := parseINIOptionalBool(kv[p.key], p.dst); err != nil {
			return fmt.Errorf("safety.%s: %w", p.key, err)
		}
	}
	return nil
}

func (s *Store) applyINISSHProfiles(sec iniSectionMap) error {
	for name, kv := range sec {
		if !strings.HasPrefix(name, "ssh.") {
			continue
		}
		profName := strings.TrimSpace(strings.TrimPrefix(name, "ssh."))
		prof, err := buildINIProfile(profName, kv)
		if err != nil {
			return err
		}
		s.mergeINIProfile(prof)
	}
	return nil
}

func buildINIProfile(name string, kv map[string]string) (SSHProfile, error) {
	port := 22
	if err := parseINIOptionalInt(kv["port"], &port); err != nil {
		return SSHProfile{}, fmt.Errorf("ssh.%s.port: %w", name, err)
	}
	var insecure bool
	if err := parseINIOptionalBool(kv["insecure_host_key"], &insecure); err != nil {
		return SSHProfile{}, fmt.Errorf("ssh.%s.insecure_host_key: %w", name, err)
	}
	return validateProfileInput(SSHProfile{
		Name:            name,
		Host:            kv["host"],
		Port:            port,
		User:            kv["user"],
		KeyPath:         kv["key_path"],
		Passphrase:      resolveINIEnv(kv["passphrase"], kv["passphrase_env"]),
		Password:        resolveINIEnv(kv["password"], kv["password_env"]),
		InsecureHostKey: insecure,
		Description:     kv["description"],
	})
}

func (s *Store) mergeINIProfile(prof SSHProfile) {
	prof.HasPassphrase = prof.Passphrase != ""
	prof.HasPassword = prof.Password != ""
	for i, cur := range s.settings.SSHProfiles {
		if strings.EqualFold(cur.Name, prof.Name) {
			mergeProfileSecrets(&prof, cur, false, false)
			prof.HasPassphrase = prof.Passphrase != ""
			prof.HasPassword = prof.Password != ""
			s.settings.SSHProfiles[i] = prof
			return
		}
	}
	s.settings.SSHProfiles = append(s.settings.SSHProfiles, prof)
}

func resolveINIEnv(direct, envName string) string {
	if strings.TrimSpace(direct) != "" {
		return direct
	}
	if key := strings.TrimSpace(envName); key != "" {
		return os.Getenv(key)
	}
	return ""
}

func parseINIOptionalInt(raw string, dst *int) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	*dst = v
	return nil
}

func parseINIOptionalInt64(raw string, dst *int64) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return err
	}
	*dst = v
	return nil
}

func parseINIOptionalBool(raw string, dst *bool) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	*dst = v
	return nil
}

func parseINIOptionalBoolPtr(raw string, dst **bool) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	*dst = &v
	return nil
}

// EnsureConfigINI resolves the target config.ini path and creates it from template if missing.
func EnsureConfigINI(explicit string) (string, error) {
	homeDir, err := defaultHomeDir()
	if err != nil {
		return "", err
	}
	target := strings.TrimSpace(explicit)
	if target != "" {
		target = expandHome(target)
	} else if info, err := os.Stat("config.ini"); err == nil && !info.IsDir() {
		target = "config.ini"
	} else {
		target = filepath.Join(homeDir, "config.ini")
	}
	if _, err := os.Stat(target); err == nil {
		return target, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	body := DefaultConfigINITemplate
	if raw, err := os.ReadFile("config.ini.example"); err == nil && len(raw) > 0 {
		body = string(raw)
	}
	if err := os.WriteFile(target, []byte(body), 0o600); err != nil {
		return "", err
	}
	return target, nil
}

// DefaultConfigINITemplate is the starter config.ini written by `web2pc conf`.
const DefaultConfigINITemplate = `# Web2PC Configuration
# Precedence: CLI flags > config.ini > ~/.web2pc/config.json > defaults

[server]
port = 0                      # 0 = pick random unused port (e.g. set 9494 to pin)
lan = false                   # true = expose WebUI on whole LAN (IPv4 + IPv6 + QR)
# hostname =                  # optional hostname override (auto-detected if empty)
# bind =                      # optional explicit bind IP (empty = dual-stack IPv4 + IPv6)
# mode = yolo                 # yolo | permission | readonly
cache_mb = 64
max_concurrency = 8
log_level = info              # trace | debug | info | warn | error
log_json = false
no_tunnel = false
no_qr = false
quiet = false
no_open = false
stdio = false

[security]
folder_jail = false
# token_env = WEB2PC_TOKEN

[tunnel]
# cf_token_env = WEB2PC_CF_TOKEN
# cf_bin = /usr/local/bin/cloudflared

[instructions]
# file = GEMINI.md
# text = "Always run make test before reporting completion."

[safety]
enabled = true
block_destructive = true
block_system_paths = true
block_credentials = true
escalate_high_risk = true
strict_git = true

# [ssh.openwrt]
# host = 192.168.1.1
# port = 22
# user = root
# key_path = ~/.ssh/id_ed25519
# description = OpenWrt router
`
