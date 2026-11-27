package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	redactedSentinel    = "[configured]"
	maxCustomInstrBytes = 64 * 1024
)

var validProfileNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// SSHProfile configures a saved SSH remote target reusable by the AI and WebUI terminal.
type SSHProfile struct {
	Name            string `json:"name"`
	Host            string `json:"host"`
	Port            int    `json:"port,omitempty"`
	User            string `json:"user,omitempty"`
	KeyPath         string `json:"key_path,omitempty"`
	Passphrase      string `json:"passphrase,omitempty"`
	Password        string `json:"password,omitempty"`
	HasPassphrase   bool   `json:"has_passphrase,omitempty"`
	HasPassword     bool   `json:"has_password,omitempty"`
	InsecureHostKey bool   `json:"insecure_host_key,omitempty"`
	Description     string `json:"description,omitempty"`
}

// SSHProfileUpdate carries profile mutations while allowing selective secret clearing.
type SSHProfileUpdate struct {
	SSHProfile
	ClearPassphrase bool `json:"clear_passphrase,omitempty"`
	ClearPassword   bool `json:"clear_password,omitempty"`
}

// LookupSSHProfile returns a saved SSH profile by case-insensitive name.
func (s *Store) LookupSSHProfile(name string) (SSHProfile, bool) {
	want := strings.TrimSpace(name)
	if want == "" {
		return SSHProfile{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.settings.SSHProfiles {
		if strings.EqualFold(p.Name, want) {
			return p, true
		}
	}
	return SSHProfile{}, false
}

// UpsertSSHProfile creates or updates a validated SSH profile while preserving masked secrets.
func (s *Store) UpsertSSHProfile(u SSHProfileUpdate) error {
	prof, err := validateProfileInput(u.SSHProfile)
	if err != nil {
		return err
	}
	s.mu.Lock()
	idx := -1
	for i, existing := range s.settings.SSHProfiles {
		if strings.EqualFold(existing.Name, prof.Name) {
			idx = i
			mergeProfileSecrets(&prof, existing, u.ClearPassphrase, u.ClearPassword)
			break
		}
	}
	prof.HasPassphrase = prof.Passphrase != ""
	prof.HasPassword = prof.Password != ""
	if idx >= 0 {
		s.settings.SSHProfiles[idx] = prof
	} else {
		s.settings.SSHProfiles = append(s.settings.SSHProfiles, prof)
	}
	slices.SortFunc(s.settings.SSHProfiles, func(a, b SSHProfile) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

// DeleteSSHProfile removes a named SSH profile from configuration.
func (s *Store) DeleteSSHProfile(name string) error {
	want := strings.TrimSpace(name)
	if want == "" {
		return errors.New("profile name is required")
	}
	s.mu.Lock()
	idx := -1
	for i, p := range s.settings.SSHProfiles {
		if strings.EqualFold(p.Name, want) {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return fmt.Errorf("SSH profile %q not found", want)
	}
	s.settings.SSHProfiles = append(s.settings.SSHProfiles[:idx], s.settings.SSHProfiles[idx+1:]...)
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

// SetSystemInstructions validates and persists the optional file path and custom text.
func (s *Store) SetSystemInstructions(filePath, customText string) error {
	cleanPath := strings.TrimSpace(filePath)
	if cleanPath != "" {
		resolved := s.resolveInstructionPath(cleanPath, s.Get().ProjectRoot)
		if _, _, err := readInstructionFile(resolved); err != nil {
			return fmt.Errorf("system instructions file %q: %w", cleanPath, err)
		}
	}
	s.mu.Lock()
	s.settings.SystemInstructionsFile = cleanPath
	s.settings.SystemInstructionsText = customText
	snap := s.snapshotLocked()
	s.mu.Unlock()
	s.persistAndNotify(snap)
	return nil
}

type instrCacheEntry struct {
	valid    bool
	filePath string
	text     string
	mtimeNs  int64
	size     int64
	combined string
	digest   string
	fileErr  string
}

// ResolveSystemInstructions dynamically loads the configured file and combines it with custom text.
func (s *Store) ResolveSystemInstructions() (string, string) {
	combined, _, fileErr := s.ResolveSystemInstructionsWithDigest()
	return combined, fileErr
}

// ResolveSystemInstructionsWithDigest returns combined instructions and their cached digest,
// avoiding file reads and SHA-256 hashing when neither text nor file mtime/size changed.
func (s *Store) ResolveSystemInstructionsWithDigest() (string, string, string) {
	s.mu.RLock()
	fileRaw, customText, root := s.settings.SystemInstructionsFile, s.settings.SystemInstructionsText, s.settings.ProjectRoot
	s.mu.RUnlock()
	if fileRaw == "" && strings.TrimSpace(customText) == "" {
		return "", "", ""
	}
	resolved, mtimeNs, size, statErr := s.statInstructionFile(fileRaw, root)

	s.instrMu.Lock()
	defer s.instrMu.Unlock()
	c := &s.instrCache
	if statErr == nil && c.matches(resolved, customText, mtimeNs, size) {
		return c.combined, c.digest, ""
	}
	combined, fileErr := buildCombinedInstructions(fileRaw, resolved, customText, statErr)
	digest := InstructionsDigest(combined)
	*c = instrCacheEntry{
		valid: statErr == nil, filePath: resolved, text: customText,
		mtimeNs: mtimeNs, size: size, combined: combined, digest: digest, fileErr: fileErr,
	}
	return combined, digest, fileErr
}

func (c *instrCacheEntry) matches(resolved, customText string, mtimeNs, size int64) bool {
	if !c.valid || c.fileErr != "" || c.filePath != resolved || c.text != customText {
		return false
	}
	if c.mtimeNs != mtimeNs || c.size != size {
		return false
	}
	return resolved == "" || time.Since(time.Unix(0, mtimeNs)) > 5*time.Millisecond
}

func (s *Store) statInstructionFile(fileRaw, root string) (string, int64, int64, error) {
	if fileRaw == "" {
		return "", 0, 0, nil
	}
	resolved := s.resolveInstructionPath(fileRaw, root)
	info, err := os.Stat(resolved)
	if err != nil {
		return resolved, 0, 0, err
	}
	if info.IsDir() {
		return resolved, 0, 0, fmt.Errorf("%s is a directory", resolved)
	}
	return resolved, info.ModTime().UnixNano(), info.Size(), nil
}

func buildCombinedInstructions(fileRaw, resolved, customText string, statErr error) (string, string) {
	filePart, fileErr := "", ""
	if statErr != nil {
		fileErr = statErr.Error()
	} else if resolved != "" {
		txt, truncated, err := readInstructionFile(resolved)
		if err != nil {
			fileErr = err.Error()
		} else if trimmedFile := strings.TrimSpace(txt); trimmedFile != "" {
			suffix := ""
			if truncated {
				suffix = "\n...[truncated at 64 KiB]"
			}
			filePart = fmt.Sprintf("### Instructions File (%s)\n%s%s", fileRaw, trimmedFile, suffix)
		}
	}
	textPart := ""
	if trimmed := strings.TrimSpace(customText); trimmed != "" {
		textPart = "### Custom Instructions\n" + trimmed
	}
	return joinInstructionParts(filePart, textPart), fileErr
}

// InstructionsDigest returns the SHA-256 hex digest of the current combined instructions.
func InstructionsDigest(combined string) string {
	if combined == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(combined))
	return hex.EncodeToString(sum[:8])
}

func validateProfileInput(p SSHProfile) (SSHProfile, error) {
	p.Name = strings.TrimSpace(p.Name)
	p.Host = strings.TrimSpace(p.Host)
	p.User = strings.TrimSpace(p.User)
	p.KeyPath = strings.TrimSpace(p.KeyPath)
	p.Description = strings.TrimSpace(p.Description)
	if !validProfileNameRe.MatchString(p.Name) {
		return SSHProfile{}, errors.New("profile name must match [a-zA-Z0-9._-] and start with alphanumeric")
	}
	if p.Host == "" || strings.ContainsAny(p.Host, " \t\r\n") {
		return SSHProfile{}, errors.New("SSH host is required and cannot contain whitespace")
	}
	if p.Port == 0 {
		p.Port = 22
	}
	if p.Port < 1 || p.Port > 65535 {
		return SSHProfile{}, fmt.Errorf("invalid SSH port %d (must be 1-65535)", p.Port)
	}
	if p.User == "" {
		p.User = "root"
	}
	if p.Passphrase == redactedSentinel {
		p.Passphrase = ""
	}
	if p.Password == redactedSentinel {
		p.Password = ""
	}
	return p, nil
}

func mergeProfileSecrets(dst *SSHProfile, existing SSHProfile, clearPass, clearPwd bool) {
	if clearPass {
		dst.Passphrase = ""
	} else if dst.Passphrase == "" {
		dst.Passphrase = existing.Passphrase
	}
	if clearPwd {
		dst.Password = ""
	} else if dst.Password == "" {
		dst.Password = existing.Password
	}
}

func normalizePersistedProfiles(raw []SSHProfile) []SSHProfile {
	out := make([]SSHProfile, 0, len(raw))
	for _, p := range raw {
		norm, err := validateProfileInput(p)
		if err != nil {
			continue
		}
		norm.HasPassphrase = norm.Passphrase != ""
		norm.HasPassword = norm.Password != ""
		out = append(out, norm)
	}
	return out
}

func redactProfiles(in []SSHProfile) []SSHProfile {
	if len(in) == 0 {
		return nil
	}
	out := make([]SSHProfile, len(in))
	for i, p := range in {
		p.HasPassphrase = p.Passphrase != "" || p.HasPassphrase
		p.HasPassword = p.Password != "" || p.HasPassword
		if p.Passphrase != "" {
			p.Passphrase = redactedSentinel
		}
		if p.Password != "" {
			p.Password = redactedSentinel
		}
		out[i] = p
	}
	return out
}

func (s *Store) resolveInstructionPath(raw, projectRoot string) string {
	p := expandHome(strings.TrimSpace(raw))
	if !filepath.IsAbs(p) && projectRoot != "" {
		p = filepath.Join(projectRoot, p)
	}
	return filepath.Clean(p)
}

func readInstructionFile(path string) (string, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false, err
	}
	if info.IsDir() {
		return "", false, fmt.Errorf("%s is a directory", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	if len(raw) > maxCustomInstrBytes {
		return string(raw[:maxCustomInstrBytes]), true, nil
	}
	return string(raw), false, nil
}

func joinInstructionParts(filePart, textPart string) string {
	switch {
	case filePart != "" && textPart != "":
		return filePart + "\n\n" + textPart
	case filePart != "":
		return filePart
	default:
		return textPart
	}
}
