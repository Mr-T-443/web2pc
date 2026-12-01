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

const (
	defaultCacheMB            = 64
	defaultMaxConcurrency     = 8
	defaultMaxFileSizeBytes   = int64(10 * 1024 * 1024)
	defaultMaxOutputChars     = 40_000
	defaultApprovalTimeoutSec = 120
	maxRecentProjects         = 10
	tokenRandomBytes          = 24
)

type Settings struct {
	Mode                   PermissionMode `json:"mode"`
	ProjectRoot            string         `json:"project_root"`
	RecentProjects         []string       `json:"recent_projects"`
	FolderJail             bool           `json:"folder_jail"`
	CacheMB                int            `json:"cache_mb"`
	MaxConcurrency         int            `json:"max_concurrency"`
	MaxFileSizeBytes       int64          `json:"max_file_size_bytes"`
	MaxOutputChars         int            `json:"max_output_chars"`
	ApprovalTimeoutSec     int            `json:"approval_timeout_sec"`
	LogLevel               string         `json:"log_level"`
	CFToken                string         `json:"cf_token,omitempty"`
	CFBin                  string         `json:"cf_bin,omitempty"`
	Safety                 safety.Policy  `json:"safety"`
	SSHProfiles            []SSHProfile   `json:"ssh_profiles,omitempty"`
	SystemInstructionsFile string         `json:"system_instructions_file,omitempty"`
	SystemInstructionsText string         `json:"system_instructions_text,omitempty"`
}

type LoadOptions struct {
	ConfigPath             string
	ProjectDir             string
	ModeOverride           string
	TokenOverride          string
	RotateToken            bool
	FolderJail             *bool
	CacheMB                int
	MaxConcurrency         int
	MaxOutChars            int
	LogLevel               string
	CFToken                string
	CFBin                  string
	SystemInstructionsFile string
	SystemInstructionsText string
}

type Store struct {
	mu         sync.RWMutex
	homeDir    string
	cfgFile    string
	tokFile    string
	iniFile    string
	iniToken   string
	iniRuntime RuntimeFlags
	token      string
	settings   Settings
	onChange   func(Settings)
	instrMu    sync.Mutex
	instrCache instrCacheEntry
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
			FolderJail:         false,
			CacheMB:            defaultCacheMB,
			MaxConcurrency:     defaultMaxConcurrency,
			MaxFileSizeBytes:   defaultMaxFileSizeBytes,
			MaxOutputChars:     defaultMaxOutputChars,
			ApprovalTimeoutSec: defaultApprovalTimeoutSec,
			LogLevel:           "info",
			Safety:             safety.DefaultPolicy(),
		},
	}
	s.loadPersisted()
	if err := s.applyINIAndOverrides(opts, homeDir); err != nil {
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

func (s *Store) applyINIAndOverrides(opts LoadOptions, homeDir string) error {
	if iniPath, found, err := resolveConfigINIPath(opts.ConfigPath, homeDir); err != nil {
		return err
	} else if found {
		s.iniFile = iniPath
		if err := s.loadINIFile(iniPath); err != nil {
			return err
		}
	}
	if err := s.applyOverrides(opts); err != nil {
		return err
	}
	tokOverride := opts.TokenOverride
	if tokOverride == "" {
		tokOverride = s.iniToken
	}
	return s.initToken(opts.RotateToken, tokOverride)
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
	var keyMap map[string]json.RawMessage
	if json.Unmarshal(raw, &keyMap) == nil {
		if _, ok := keyMap["safety"]; ok {
			s.settings.Safety = loaded.Safety
		}
	}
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
	if len(loaded.SSHProfiles) > 0 {
		s.settings.SSHProfiles = normalizePersistedProfiles(loaded.SSHProfiles)
	}
	s.settings.SystemInstructionsFile = strings.TrimSpace(loaded.SystemInstructionsFile)
	s.settings.SystemInstructionsText = loaded.SystemInstructionsText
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
	if opts.SystemInstructionsFile != "" {
		s.settings.SystemInstructionsFile = strings.TrimSpace(opts.SystemInstructionsFile)
	}
	if opts.SystemInstructionsText != "" {
		s.settings.SystemInstructionsText = opts.SystemInstructionsText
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

func (s *Store) HomeDir() string          { return s.homeDir }
func (s *Store) Token() string            { return s.token }
func (s *Store) ConfigINIPath() string    { return s.iniFile }
func (s *Store) INIRuntime() RuntimeFlags { return s.iniRuntime }

func (s *Store) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked()
}

// Mode returns the current permission mode without cloning Settings slices.
func (s *Store) Mode() PermissionMode {
	s.mu.RLock()
	m := s.settings.Mode
	s.mu.RUnlock()
	return m
}

// FastLimits returns hot-path execution limits without cloning Settings slices.
func (s *Store) FastLimits() (PermissionMode, int, int, int) {
	s.mu.RLock()
	m := s.settings.Mode
	maxOut := s.settings.MaxOutputChars
	aprSec := s.settings.ApprovalTimeoutSec
	conc := s.settings.MaxConcurrency
	s.mu.RUnlock()
	return m, maxOut, aprSec, conc
}

// ProjectRoot returns the current project root without cloning Settings slices.
func (s *Store) ProjectRoot() string {
	s.mu.RLock()
	root := s.settings.ProjectRoot
	s.mu.RUnlock()
	return root
}

// MaxFileSizeBytes returns the max file size limit without cloning Settings slices.
func (s *Store) MaxFileSizeBytes() int64 {
	s.mu.RLock()
	n := s.settings.MaxFileSizeBytes
	s.mu.RUnlock()
	return n
}

func (s *Store) pathSettings() (string, bool) {
	s.mu.RLock()
	root := s.settings.ProjectRoot
	jail := s.settings.FolderJail
	s.mu.RUnlock()
	return root, jail
}

// Redacted returns a UI-safe Settings copy without exposing CFToken or SSH secrets.
func (s *Store) Redacted() Settings {
	cp := s.Get()
	if cp.CFToken != "" {
		cp.CFToken = "[configured]"
	}
	cp.SSHProfiles = redactProfiles(cp.SSHProfiles)
	return cp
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

// UpdateRuntimeLimits validates and updates live runtime tuning parameters.
func (s *Store) UpdateRuntimeLimits(approvalSec, maxConc, maxOut *int) error {
	if err := validateOptionalRange("approval_timeout_sec", approvalSec, 10, 3600); err != nil {
		return err
	}
	if err := validateOptionalRange("max_concurrency", maxConc, 1, 32); err != nil {
		return err
	}
	if err := validateOptionalRange("max_output_chars", maxOut, 4000, 500000); err != nil {
		return err
	}
	changed := false
	s.mu.Lock()
	if approvalSec != nil {
		s.settings.ApprovalTimeoutSec = *approvalSec
		changed = true
	}
	if maxConc != nil {
		s.settings.MaxConcurrency = *maxConc
		changed = true
	}
	if maxOut != nil {
		s.settings.MaxOutputChars = *maxOut
		changed = true
	}
	snap := s.snapshotLocked()
	s.mu.Unlock()
	if changed {
		s.persistAndNotify(snap)
	}
	return nil
}

func validateOptionalRange(name string, ptr *int, lo, hi int) error {
	if ptr != nil && (*ptr < lo || *ptr > hi) {
		return fmt.Errorf("%s must be between %d and %d", name, lo, hi)
	}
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
	root, jail := s.pathSettings()
	p := strings.TrimSpace(raw)
	if p == "" {
		p = "."
	}
	p = expandHome(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false, err
	}
	resolved, err := resolveWithMissingTail(abs)
	if err != nil {
		return "", false, err
	}
	outside := !isWithinRoot(root, resolved)
	if jail && outside {
		return "", true, fmt.Errorf("access denied: %s escapes project jail %s", raw, root)
	}
	return resolved, outside, nil
}

func (s *Store) AssertWritable(resolved string) error {
	root, jail := s.pathSettings()
	if jail && !isWithinRoot(root, resolved) {
		return fmt.Errorf("write denied: %s escapes project jail", resolved)
	}
	if isWithinRoot(s.homeDir, resolved) {
		return errors.New("write denied: cannot modify web2pc config directory")
	}
	return nil
}

func (s *Store) RelOf(resolved string) string {
	root := s.ProjectRoot()
	rel, err := filepath.Rel(root, resolved)
	if err == nil && rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(resolved)
}

func (s *Store) snapshotLocked() Settings {
	cp := s.settings
	cp.RecentProjects = slices.Clone(s.settings.RecentProjects)
	cp.SSHProfiles = slices.Clone(s.settings.SSHProfiles)
	return cp
}

func (s *Store) persistAndNotify(snap Settings) {
	if b, err := json.MarshalIndent(snap, "", "  "); err == nil {
		_ = writeAtomicFile(s.cfgFile, append(b, '\n'), 0o600)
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

func writeAtomicFile(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
