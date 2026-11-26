package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"web2pc/internal/safety"
)

type PermissionMode string

const (
	ModeYOLO       PermissionMode = "yolo"
	ModePermission PermissionMode = "permission"
	ModeReadOnly   PermissionMode = "readonly"
)

type ConnectivityMode string

const (
	ConnectivityCloudflare ConnectivityMode = "cloudflare"
	ConnectivityDDNS       ConnectivityMode = "ddns"
)

func ParseConnectivity(raw string) (ConnectivityMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "cloudflare", "cf", "tunnel":
		return ConnectivityCloudflare, nil
	case "ddns", "direct":
		return ConnectivityDDNS, nil
	default:
		return "", fmt.Errorf("invalid connectivity mode %q (use cloudflare or ddns)", raw)
	}
}

type DDNSConfig struct {
	Hostname         string `json:"hostname"`
	Provider         string `json:"provider"` // external | dynu | duckdns | cloudflare | dyndns2 | custom
	Username         string `json:"username,omitempty"`
	Password         string `json:"password,omitempty"`
	Token            string `json:"token,omitempty"`
	CustomURL        string `json:"custom_url,omitempty"`
	ListenPort       int    `json:"listen_port"`
	TLSMode          string `json:"tls_mode"` // autocert | custom
	CertFile         string `json:"cert_file,omitempty"`
	KeyFile          string `json:"key_file,omitempty"`
	CheckIntervalSec int    `json:"check_interval_sec"`
}

type OpenWrtConfig struct {
	Enabled         bool   `json:"enabled"`
	Host            string `json:"host"`
	Port            int    `json:"port"`
	User            string `json:"user"`
	Password        string `json:"password,omitempty"`
	KeyPath         string `json:"key_path,omitempty"`
	ExternalPort    int    `json:"external_port,omitempty"`
	InsecureHostKey bool   `json:"insecure_host_key,omitempty"`
}

const (
	defaultCacheMB            = 64
	defaultMaxConcurrency     = 8
	defaultDDNSPort           = 8443
	defaultDDNSIntervalSec    = 60
	defaultOpenWrtPort        = 22
	defaultMaxFileSizeBytes   = int64(10 * 1024 * 1024)
	defaultMaxOutputChars     = 40_000
	defaultApprovalTimeoutSec = 120
	maxRecentProjects         = 10
	tokenRandomBytes          = 24
)

type Settings struct {
	Mode               PermissionMode   `json:"mode"`
	ConnectivityMode   ConnectivityMode `json:"connectivity_mode"`
	ProjectRoot        string           `json:"project_root"`
	RecentProjects     []string         `json:"recent_projects"`
	FolderJail         bool             `json:"folder_jail"`
	CacheMB            int              `json:"cache_mb"`
	MaxConcurrency     int              `json:"max_concurrency"`
	MaxFileSizeBytes   int64            `json:"max_file_size_bytes"`
	MaxOutputChars     int              `json:"max_output_chars"`
	ApprovalTimeoutSec int              `json:"approval_timeout_sec"`
	LogLevel           string           `json:"log_level"`
	CFToken            string           `json:"cf_token,omitempty"`
	CFBin              string           `json:"cf_bin,omitempty"`
	DDNS               DDNSConfig       `json:"ddns"`
	OpenWrt            OpenWrtConfig    `json:"openwrt"`
	Safety             safety.Policy    `json:"safety"`
}

type LoadOptions struct {
	ConfigPath       string
	ProjectDir       string
	ModeOverride     string
	ConnectivityMode string
	DDNSHost         string
	DDNSPort         int
	TokenOverride    string
	RotateToken      bool
	FolderJail       *bool
	CacheMB          int
	MaxConcurrency   int
	MaxOutChars      int
	LogLevel         string
	CFToken          string
	CFBin            string
}

type Store struct {
	mu       sync.RWMutex
	homeDir  string
	cfgFile  string
	tokFile  string
	token    string
	settings Settings
	onChange func(Settings)
}

// ParseMode normalizes mode aliases (auto->yolo, perma->permission).
func ParseMode(raw string) (PermissionMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yolo", "auto":
		return ModeYOLO, nil
	case "permission", "perma":
		return ModePermission, nil
	case "readonly", "ro":
		return ModeReadOnly, nil
	default:
		return "", fmt.Errorf("invalid mode %q (use yolo, permission, or readonly)", raw)
	}
}

func ValidLogLevel(lvl string) bool {
	switch strings.ToLower(strings.TrimSpace(lvl)) {
	case "trace", "debug", "info", "warn", "error":
		return true
	default:
		return false
	}
}

func defaultHomeDir() (string, error) {
	if env := os.Getenv("WEB2PC_HOME"); env != "" {
		return filepath.Abs(env)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".web2pc"), nil
}

func Load(opts LoadOptions) (*Store, error) {
	homeDir, err := defaultHomeDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{
		homeDir: homeDir,
		cfgFile: filepath.Join(homeDir, "config.json"),
		tokFile: filepath.Join(homeDir, "token"),
		settings: Settings{
			Mode:               ModeYOLO,
			ConnectivityMode:   ConnectivityCloudflare,
			FolderJail:         false,
			CacheMB:            defaultCacheMB,
			MaxConcurrency:     defaultMaxConcurrency,
			MaxFileSizeBytes:   defaultMaxFileSizeBytes,
			MaxOutputChars:     defaultMaxOutputChars,
			ApprovalTimeoutSec: defaultApprovalTimeoutSec,
			LogLevel:           "info",
			DDNS: DDNSConfig{
				Provider:         "external",
				ListenPort:       defaultDDNSPort,
				TLSMode:          "autocert",
				CheckIntervalSec: defaultDDNSIntervalSec,
			},
			OpenWrt: OpenWrtConfig{
				Host: "192.168.1.1",
				Port: defaultOpenWrtPort,
				User: "root",
			},
			Safety: safety.DefaultPolicy(),
		},
	}
	s.loadPersisted()
	s.ensureAndLoadINI(opts.ConfigPath)
	if err := s.applyOverrides(opts); err != nil {
		return nil, err
	}
	if err := s.initToken(opts.RotateToken, opts.TokenOverride); err != nil {
		return nil, err
	}
	target := opts.ProjectDir
	if target == "" {
		target = s.settings.ProjectRoot
	}
	if target == "" {
		target = "."
	}
	if err := s.SetProject(target); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) loadPersisted() {
	raw, err := os.ReadFile(s.cfgFile)
	if err != nil {
		return
	}
	var loaded Settings
	if json.Unmarshal(raw, &loaded) != nil {
		return
	}
	if m, err := ParseMode(string(loaded.Mode)); err == nil {
		s.settings.Mode = m
	}
	if loaded.ProjectRoot != "" {
		s.settings.ProjectRoot = loaded.ProjectRoot
	}
	if len(loaded.RecentProjects) > 0 {
		s.settings.RecentProjects = loaded.RecentProjects
	}
	s.settings.FolderJail = loaded.FolderJail
	s.applyPersistedLimits(loaded)
}

func (s *Store) applyPersistedLimits(loaded Settings) {
	if loaded.CacheMB > 0 {
		s.settings.CacheMB = loaded.CacheMB
	}
	if loaded.MaxConcurrency > 0 {
		s.settings.MaxConcurrency = max(1, min(loaded.MaxConcurrency, 32))
	}
	if loaded.MaxFileSizeBytes > 0 {
		s.settings.MaxFileSizeBytes = loaded.MaxFileSizeBytes
	}
	if loaded.MaxOutputChars > 0 {
		s.settings.MaxOutputChars = loaded.MaxOutputChars
	}
	if loaded.ApprovalTimeoutSec > 0 {
		s.settings.ApprovalTimeoutSec = loaded.ApprovalTimeoutSec
	}
	if ValidLogLevel(loaded.LogLevel) {
		s.settings.LogLevel = strings.ToLower(loaded.LogLevel)
	}
	s.settings.CFToken = loaded.CFToken
	s.settings.CFBin = loaded.CFBin
	s.applyPersistedNetwork(loaded)
}

func (s *Store) applyPersistedNetwork(loaded Settings) {
	if c, err := ParseConnectivity(string(loaded.ConnectivityMode)); err == nil && loaded.ConnectivityMode != "" {
		s.settings.ConnectivityMode = c
	}
	if loaded.DDNS.Hostname != "" {
		mergeDDNSConfig(&s.settings.DDNS, loaded.DDNS)
	}
	if loaded.OpenWrt.Host != "" {
		mergeOpenWrtConfig(&s.settings.OpenWrt, loaded.OpenWrt)
	}
}

func (s *Store) applyOverrides(opts LoadOptions) error {
	if opts.ModeOverride != "" {
		m, err := ParseMode(opts.ModeOverride)
		if err != nil {
			return err
		}
		s.settings.Mode = m
	}
	if opts.FolderJail != nil {
		s.settings.FolderJail = *opts.FolderJail
	}
	if opts.CacheMB > 0 {
		s.settings.CacheMB = opts.CacheMB
	}
	if opts.MaxConcurrency > 0 {
		s.settings.MaxConcurrency = max(1, min(opts.MaxConcurrency, 32))
	}
	if opts.MaxOutChars > 0 {
		s.settings.MaxOutputChars = opts.MaxOutChars
	}
	if opts.LogLevel != "" {
		if !ValidLogLevel(opts.LogLevel) {
			return fmt.Errorf("invalid log level %q", opts.LogLevel)
		}
		s.settings.LogLevel = strings.ToLower(opts.LogLevel)
	}
	s.applyTunnelOverrides(opts)
	return nil
}

func (s *Store) applyTunnelOverrides(opts LoadOptions) {
	if opts.CFToken != "" {
		s.settings.CFToken = opts.CFToken
	}
	if opts.CFBin != "" {
		s.settings.CFBin = opts.CFBin
	}
	if opts.ConnectivityMode != "" {
		if c, err := ParseConnectivity(opts.ConnectivityMode); err == nil {
			s.settings.ConnectivityMode = c
		}
	}
	if opts.DDNSHost != "" {
		s.settings.DDNS.Hostname = strings.TrimSpace(opts.DDNSHost)
	}
	if opts.DDNSPort > 0 {
		s.settings.DDNS.ListenPort = opts.DDNSPort
	}
	s.applyNetEnvOverrides()
}

func (s *Store) applyNetEnvOverrides() {
	if v := os.Getenv("WEB2PC_CONNECTIVITY"); v != "" {
		if c, err := ParseConnectivity(v); err == nil {
			s.settings.ConnectivityMode = c
		}
	}
	strMap := []struct {
		key string
		dst *string
	}{
		{"WEB2PC_DDNS_HOST", &s.settings.DDNS.Hostname},
		{"WEB2PC_DDNS_PROVIDER", &s.settings.DDNS.Provider},
		{"WEB2PC_DDNS_USER", &s.settings.DDNS.Username},
		{"WEB2PC_DDNS_PASS", &s.settings.DDNS.Password},
		{"WEB2PC_DDNS_TOKEN", &s.settings.DDNS.Token},
		{"WEB2PC_ROUTER_HOST", &s.settings.OpenWrt.Host},
		{"WEB2PC_ROUTER_USER", &s.settings.OpenWrt.User},
		{"WEB2PC_ROUTER_PASS", &s.settings.OpenWrt.Password},
		{"WEB2PC_ROUTER_KEY", &s.settings.OpenWrt.KeyPath},
	}
	for _, m := range strMap {
		if v := strings.TrimSpace(os.Getenv(m.key)); v != "" {
			*m.dst = v
		}
	}
}

func (s *Store) initToken(rotate bool, override string) error {
	if override != "" {
		s.token = override
		return nil
	}
	if !rotate {
		if raw, err := os.ReadFile(s.tokFile); err == nil {
			if tok := strings.TrimSpace(string(raw)); tok != "" {
				s.token = tok
				return nil
			}
		}
	}
	b := make([]byte, tokenRandomBytes)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	s.token = hex.EncodeToString(b)
	return os.WriteFile(s.tokFile, []byte(s.token+"\n"), 0o600)
}

func (s *Store) HomeDir() string { return s.homeDir }
func (s *Store) Token() string   { return s.token }

func (s *Store) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked()
}

// Redacted returns a UI-safe Settings copy without exposing secrets.
func (s *Store) Redacted() Settings {
	cp := s.Get()
	if cp.CFToken != "" {
		cp.CFToken = "[configured]"
	}
	if cp.DDNS.Password != "" {
		cp.DDNS.Password = "[configured]"
	}
	if cp.DDNS.Token != "" {
		cp.DDNS.Token = "[configured]"
	}
	if cp.OpenWrt.Password != "" {
		cp.OpenWrt.Password = "[configured]"
	}
	return cp
}

func (s *Store) SetConnectivity(mode ConnectivityMode, ddnsCfg *DDNSConfig, owrtCfg *OpenWrtConfig) error {
	m, err := ParseConnectivity(string(mode))
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.settings.ConnectivityMode = m
	if ddnsCfg != nil {
		mergeDDNSConfig(&s.settings.DDNS, *ddnsCfg)
	}
	if owrtCfg != nil {
		mergeOpenWrtConfig(&s.settings.OpenWrt, *owrtCfg)
	}
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

func mergeDDNSConfig(dst *DDNSConfig, in DDNSConfig) {
	if in.Password == "" || in.Password == "[configured]" {
		in.Password = dst.Password
	}
	if in.Token == "" || in.Token == "[configured]" {
		in.Token = dst.Token
	}
	if in.Provider == "" {
		in.Provider = "external"
	}
	if in.ListenPort <= 0 {
		in.ListenPort = defaultDDNSPort
	}
	if in.TLSMode == "" {
		in.TLSMode = "autocert"
	}
	if in.CheckIntervalSec <= 0 {
		in.CheckIntervalSec = defaultDDNSIntervalSec
	}
	*dst = in
}

func mergeOpenWrtConfig(dst *OpenWrtConfig, in OpenWrtConfig) {
	if in.Password == "" || in.Password == "[configured]" {
		in.Password = dst.Password
	}
	if in.Host == "" {
		in.Host = "192.168.1.1"
	}
	if in.Port <= 0 {
		in.Port = defaultOpenWrtPort
	}
	if in.User == "" {
		in.User = "root"
	}
	*dst = in
}

func (s *Store) SetOnChange(fn func(Settings)) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *Store) SetMode(mode PermissionMode) error {
	m, err := ParseMode(string(mode))
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.settings.Mode = m
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

func (s *Store) SetFolderJail(enabled bool) {
	s.mu.Lock()
	s.settings.FolderJail = enabled
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
}

func (s *Store) SetSafetyPolicy(p safety.Policy) {
	s.mu.Lock()
	s.settings.Safety = p
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
}

func (s *Store) SetLogLevel(level string) error {
	if !ValidLogLevel(level) {
		return fmt.Errorf("invalid log level %q", level)
	}
	s.mu.Lock()
	s.settings.LogLevel = strings.ToLower(strings.TrimSpace(level))
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

func (s *Store) SetProject(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return errors.New("project path cannot be empty")
	}
	trimmed = expandHome(trimmed)
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return err
	}
	realPath, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return fmt.Errorf("project path %q: %w", path, err)
	}
	st, err := os.Stat(realPath)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", realPath)
	}
	s.mu.Lock()
	s.settings.ProjectRoot = realPath
	s.settings.RecentProjects = pushRecent(s.settings.RecentProjects, realPath)
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

func (s *Store) ResolvePath(raw string) (string, bool, error) {
	st := s.Get()
	p := strings.TrimSpace(raw)
	if p == "" {
		p = "."
	}
	p = expandHome(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(st.ProjectRoot, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false, err
	}
	resolved, err := resolveWithMissingTail(abs)
	if err != nil {
		return "", false, err
	}
	outside := !isWithinRoot(st.ProjectRoot, resolved)
	if st.FolderJail && outside {
		return "", true, fmt.Errorf("access denied: %s escapes project jail %s", raw, st.ProjectRoot)
	}
	return resolved, outside, nil
}

func (s *Store) AssertWritable(resolved string) error {
	st := s.Get()
	if st.FolderJail && !isWithinRoot(st.ProjectRoot, resolved) {
		return fmt.Errorf("write denied: %s escapes project jail", resolved)
	}
	if isWithinRoot(s.homeDir, resolved) {
		return errors.New("write denied: cannot modify web2pc config directory")
	}
	return nil
}

func (s *Store) RelOf(resolved string) string {
	root := s.Get().ProjectRoot
	rel, err := filepath.Rel(root, resolved)
	if err == nil && rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(resolved)
}

func (s *Store) snapshotLocked() Settings {
	cp := s.settings
	cp.RecentProjects = slices.Clone(s.settings.RecentProjects)
	return cp
}

func (s *Store) persistAndNotify(snap Settings) {
	if b, err := json.MarshalIndent(snap, "", "  "); err == nil {
		_ = os.WriteFile(s.cfgFile, b, 0o600)
	}
	s.mu.RLock()
	fn := s.onChange
	s.mu.RUnlock()
	if fn != nil {
		fn(snap)
	}
}

func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") && !strings.HasPrefix(p, "~\\") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}

func resolveWithMissingTail(abs string) (string, error) {
	cur := abs
	var tail []string
	for {
		realPath, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				realPath = filepath.Join(realPath, tail[i])
			}
			return filepath.Clean(realPath), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func pushRecent(list []string, item string) []string {
	out := []string{item}
	for _, p := range list {
		if p != item {
			out = append(out, p)
		}
		if len(out) >= maxRecentProjects {
			break
		}
	}
	return out
}
