package fsops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"web2pc/internal/cache"
	"web2pc/internal/config"

	"github.com/pmezard/go-difflib/difflib"
)

const (
	maxFetchBodyBytes = 300_000
	maxFetchRedirects = 5
	defaultTreeDepth  = 4
	defaultMaxSearch  = 200
)

type ReadParams struct {
	Path     string `json:"path,omitempty"`
	Start    int    `json:"start,omitempty"`
	End      int    `json:"end,omitempty"`
	Numbered *bool  `json:"numbered,omitempty"`
	Tree     bool   `json:"tree,omitempty"`
	Depth    int    `json:"depth,omitempty"`
	Info     bool   `json:"info,omitempty"`
	DiffWith string `json:"diff_with,omitempty"`
	Refresh  bool   `json:"refresh,omitempty"`
}

type SearchParams struct {
	Query         string `json:"query"`
	Path          string `json:"path,omitempty"`
	Glob          string `json:"glob,omitempty"`
	Regex         bool   `json:"regex,omitempty"`
	CaseSensitive bool   `json:"case_sensitive,omitempty"`
	NamesOnly     bool   `json:"names_only,omitempty"`
	Context       int    `json:"context,omitempty"`
	MaxResults    int    `json:"max_results,omitempty"`
	Refresh       bool   `json:"refresh,omitempty"`
}

type Service struct {
	store      *config.Store
	cache      *cache.WorkspaceCache
	httpClient *http.Client
}

func NewService(store *config.Store, c *cache.WorkspaceCache) *Service {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return ssrfSafeDial(ctx, dialer, network, addr)
		},
	}
	client := &http.Client{
		Timeout:   20 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxFetchRedirects {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return errors.New("redirect to non-HTTPS URL blocked")
			}
			return nil
		},
	}
	return &Service{store: store, cache: c, httpClient: client}
}

func (s *Service) Read(ctx context.Context, p ReadParams) (string, bool, error) {
	if strings.HasPrefix(p.Path, "https://") {
		txt, err := s.FetchURL(ctx, p.Path)
		return txt, false, err
	}
	resolved, _, err := s.store.ResolvePath(p.Path)
	if err != nil {
		return "", false, err
	}
	if p.Info {
		txt, err := s.fileInfo(resolved)
		return txt, false, err
	}
	if p.DiffWith != "" {
		txt, err := s.diffTarget(ctx, resolved, p.DiffWith)
		return txt, false, err
	}
	st, err := os.Stat(resolved)
	if err != nil {
		return "", false, err
	}
	if st.IsDir() {
		return s.readDirectory(resolved, p)
	}
	return s.readTextFile(resolved, p)
}

func (s *Service) readDirectory(resolved string, p ReadParams) (string, bool, error) {
	if p.Tree {
		txt, err := s.directoryTree(resolved, p.Depth)
		return txt, false, err
	}
	return s.cache.GetDir(resolved, p.Refresh, func() (string, error) {
		return s.formatDirListing(resolved)
	})
}

func (s *Service) formatDirListing(resolved string) (string, error) {
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return "", err
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		if a.IsDir() != b.IsDir() {
			if a.IsDir() {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name()))
	})
	var sb strings.Builder
	fmt.Fprintf(&sb, "DIR %s (%s)\n", s.store.RelOf(resolved), s.store.ProjectRoot())
	limit := min(len(entries), 500)
	for _, e := range entries[:limit] {
		if e.IsDir() {
			fmt.Fprintf(&sb, "  [DIR]  %s/\n", e.Name())
			continue
		}
		var sz int64
		if info, iErr := e.Info(); iErr == nil {
			sz = info.Size()
		}
		fmt.Fprintf(&sb, "  [FILE] %s (%dB)\n", e.Name(), sz)
	}
	if len(entries) > 500 {
		fmt.Fprintf(&sb, "  ... (%d more)\n", len(entries)-500)
	}
	return sb.String(), nil
}

func (s *Service) readTextFile(resolved string, p ReadParams) (string, bool, error) {
	snap, hit, err := s.cache.GetFile(resolved, p.Refresh, s.store.MaxFileSizeBytes())
	if err != nil {
		return "", false, err
	}
	if snap.IsBinary {
		return "", hit, fmt.Errorf("%s is a binary file (%d bytes)", s.store.RelOf(resolved), snap.Size)
	}
	total := len(snap.Lines)
	rel := s.store.RelOf(resolved)
	if total == 0 {
		return fmt.Sprintf("FILE %s (0 lines)", rel), hit, nil
	}
	lo, hi := clampWindow(total, p.Start, p.End)
	numbered := p.Numbered == nil || *p.Numbered
	var sb strings.Builder
	sb.Grow(int(snap.Size) + (hi-lo)*8 + 64)
	fmt.Fprintf(&sb, "FILE %s (lines %d-%d of %d)\n", rel, lo+1, hi, total)
	writeFormattedLines(&sb, snap.Lines[lo:hi], lo+1, numbered)
	return sb.String(), hit, nil
}

func writeFormattedLines(sb *strings.Builder, lines []string, startLine int, numbered bool) {
	for i, line := range lines {
		if numbered {
			fmt.Fprintf(sb, "%5d | %s\n", startLine+i, line)
		} else {
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
}

func (s *Service) directoryTree(resolved string, maxDepth int) (string, error) {
	if maxDepth <= 0 {
		maxDepth = defaultTreeDepth
	}
	var sb strings.Builder
	sb.WriteString(s.store.RelOf(resolved) + "\n")
	err := walkTree(&sb, resolved, "", 1, maxDepth)
	return sb.String(), err
}

func walkTree(sb *strings.Builder, dir, prefix string, depth, maxDepth int) error {
	if depth > maxDepth {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var visible []os.DirEntry
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") && !cache.SkipDirs[e.Name()] {
			visible = append(visible, e)
		}
	}
	for i, e := range visible {
		conn, next := "├── ", "│   "
		if i == len(visible)-1 {
			conn, next = "└── ", "    "
		}
		sb.WriteString(prefix + conn + e.Name() + "\n")
		if e.IsDir() {
			if err := walkTree(sb, filepath.Join(dir, e.Name()), prefix+next, depth+1, maxDepth); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) fileInfo(resolved string) (string, error) {
	st, err := os.Lstat(resolved)
	if err != nil {
		return "", err
	}
	kind := "file"
	if st.Mode()&os.ModeSymlink != 0 {
		kind = "symlink"
	} else if st.IsDir() {
		kind = "dir"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "path: %s\ntype: %s\nsize: %d\nmode: %s\nmtime: %s\n",
		s.store.RelOf(resolved), kind, st.Size(), st.Mode().String(), st.ModTime().Format(time.RFC3339))
	if kind == "symlink" {
		if tgt, rErr := os.Readlink(resolved); rErr == nil {
			fmt.Fprintf(&sb, "target: %s\n", tgt)
		}
		return sb.String(), nil
	}
	if !st.IsDir() && st.Size() <= s.store.Get().MaxFileSizeBytes {
		if snap, _, cErr := s.cache.GetFile(resolved, false, s.store.Get().MaxFileSizeBytes); cErr == nil {
			fmt.Fprintf(&sb, "sha256: %s\nlines: %d\n", snap.SHA256, len(snap.Lines))
		}
	}
	return sb.String(), nil
}

func (s *Service) diffTarget(ctx context.Context, resolvedA, diffWith string) (string, error) {
	if diffWith == "HEAD" {
		out, err := s.RunGit(ctx, "diff", "--no-ext-diff", "--", s.store.RelOf(resolvedA))
		if out == "" && err == nil {
			return "(no diff vs HEAD)", nil
		}
		return out, err
	}
	resolvedB, _, err := s.store.ResolvePath(diffWith)
	if err != nil {
		return "", err
	}
	a, _, err := s.cache.GetFile(resolvedA, false, s.store.Get().MaxFileSizeBytes)
	if err != nil {
		return "", err
	}
	b, _, err := s.cache.GetFile(resolvedB, false, s.store.Get().MaxFileSizeBytes)
	if err != nil {
		return "", err
	}
	d := UnifiedDiff(s.store.RelOf(resolvedA), s.store.RelOf(resolvedB), string(a.Raw), string(b.Raw))
	if d == "" {
		return "(files are identical)", nil
	}
	return d, nil
}

func (s *Service) Search(ctx context.Context, p SearchParams) (string, int, error) {
	if p.Query == "" {
		return "", 0, errors.New("query is required")
	}
	resolved, _, err := s.store.ResolvePath(p.Path)
	if err != nil {
		return "", 0, err
	}
	files, treeHit, err := s.walkWorkspace(resolved, p.Glob, p.Refresh)
	if err != nil {
		return "", 0, err
	}
	hits := 0
	if treeHit {
		hits = 1
	}
	maxRes := p.MaxResults
	if maxRes <= 0 {
		maxRes = defaultMaxSearch
	}
	if p.NamesOnly {
		return s.filterFileNames(files, p.Query, maxRes), hits, nil
	}
	re, err := compileRegex(p.Query, p.Regex, p.CaseSensitive)
	if err != nil {
		return "", hits, err
	}
	lines, fileHits := s.parallelGrep(ctx, files, re, p.Context, maxRes, p.Refresh)
	if len(lines) == 0 {
		return "No matches.", hits + fileHits, nil
	}
	return strings.Join(lines, "\n"), hits + fileHits, nil
}

func (s *Service) walkWorkspace(resolved, glob string, refresh bool) ([]string, bool, error) {
	st, err := os.Stat(resolved)
	if err != nil {
		return nil, false, err
	}
	if !st.IsDir() {
		return []string{resolved}, false, nil
	}
	all, hit, err := s.cache.GetTree(resolved, refresh, func() ([]string, error) {
		var list []string
		err := filepath.WalkDir(resolved, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return nil
			}
			if d.IsDir() {
				if p != resolved && (cache.SkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			list = append(list, p)
			if len(list) >= 8000 {
				return filepath.SkipAll
			}
			return nil
		})
		if errors.Is(err, filepath.SkipAll) {
			err = nil
		}
		return list, err
	})
	if err != nil || glob == "" {
		return all, hit, err
	}
	var filtered []string
	for _, f := range all {
		if ok, _ := filepath.Match(glob, filepath.Base(f)); ok {
			filtered = append(filtered, f)
		}
	}
	return filtered, hit, nil
}

func (s *Service) filterFileNames(files []string, query string, maxRes int) string {
	low := strings.ToLower(query)
	isGlob := strings.ContainsAny(query, "*?[")
	var out []string
	for _, f := range files {
		base := strings.ToLower(filepath.Base(f))
		matched := strings.Contains(base, low)
		if isGlob {
			matched, _ = filepath.Match(low, base)
		}
		if matched {
			out = append(out, s.store.RelOf(f))
			if len(out) >= maxRes {
				break
			}
		}
	}
	if len(out) == 0 {
		return "No matching files."
	}
	return strings.Join(out, "\n")
}

type grepFileResult struct {
	file  string
	lines []string
	hit   bool
}

func (s *Service) parallelGrep(ctx context.Context, files []string, re *regexp.Regexp, ctxLines, maxRes int, refresh bool) ([]string, int) {
	results := make([]grepFileResult, len(files))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	maxFile := min(s.store.Get().MaxFileSizeBytes, int64(2*1024*1024))

	for i, f := range files {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(idx int, path string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = s.grepOne(path, re, ctxLines, refresh, maxFile)
		}(i, f)
	}
	wg.Wait()

	sort.SliceStable(results, func(i, j int) bool { return results[i].file < results[j].file })
	var out []string
	cacheHits := 0
	for _, r := range results {
		if r.hit {
			cacheHits++
		}
		for _, l := range r.lines {
			out = append(out, l)
			if len(out) >= maxRes {
				return out, cacheHits
			}
		}
	}
	return out, cacheHits
}

func (s *Service) grepOne(path string, re *regexp.Regexp, ctxLines int, refresh bool, maxBytes int64) grepFileResult {
	snap, hit, err := s.cache.GetFile(path, refresh, maxBytes)
	if err != nil || snap.IsBinary {
		return grepFileResult{}
	}
	rel := s.store.RelOf(path)
	var matches []string
	for i, line := range snap.Lines {
		if !re.MatchString(line) {
			continue
		}
		if ctxLines > 0 {
			lo := max(0, i-ctxLines)
			hi := min(len(snap.Lines), i+1+ctxLines)
			for j := lo; j < hi; j++ {
				sep := "-"
				if j == i {
					sep = ":"
				}
				matches = append(matches, fmt.Sprintf("%s%s%d%s %s", rel, sep, j+1, sep, trimLine(snap.Lines[j], 200)))
			}
		} else {
			matches = append(matches, fmt.Sprintf("%s:%d: %s", rel, i+1, trimLine(line, 200)))
		}
		if len(matches) >= 25 {
			break
		}
	}
	return grepFileResult{file: rel, lines: matches, hit: hit}
}

func (s *Service) RunGit(ctx context.Context, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", args...)
	cmd.Dir = s.store.Get().ProjectRoot
	out, err := cmd.CombinedOutput()
	txt := strings.TrimSpace(string(out))
	if err != nil {
		if txt != "" {
			return "", fmt.Errorf("git %s: %s", args[0], txt)
		}
		return "", err
	}
	if txt == "" {
		return "(ok)", nil
	}
	return txt, nil
}

func (s *Service) FetchURL(ctx context.Context, rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("only valid https:// URLs are permitted")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "web2pc/2.1")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBodyBytes))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("HTTP %d (%s)\n\n%s", resp.StatusCode, u.String(), string(body)), nil
}

func (s *Service) DetectInstructionFiles() []string {
	root := s.store.Get().ProjectRoot
	candidates := []string{"GEMINI.md", "CLAUDE.md", "AGENTS.md", ".cursorrules"}
	var found []string
	for _, name := range candidates {
		if st, err := os.Stat(filepath.Join(root, name)); err == nil && !st.IsDir() {
			found = append(found, name)
		}
	}
	return found
}

func UnifiedDiff(oldLabel, newLabel, oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	ud := difflib.UnifiedDiff{
		A:        difflib.SplitLines(oldText),
		B:        difflib.SplitLines(newText),
		FromFile: oldLabel,
		ToFile:   newLabel,
		Context:  3,
	}
	txt, err := difflib.GetUnifiedDiffString(ud)
	if err != nil {
		return ""
	}
	return txt
}

func ssrfSafeDial(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if IsBlockedIP(ip) {
			return nil, fmt.Errorf("blocked private/loopback IP %s", ip)
		}
	}
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("failed to dial %s", addr)
}

func IsBlockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, cidr := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4"} {
		if netip.MustParsePrefix(cidr).Contains(ip) {
			return true
		}
	}
	return false
}

func compileRegex(query string, isRegex, caseSensitive bool) (*regexp.Regexp, error) {
	expr := query
	if !isRegex {
		expr = regexp.QuoteMeta(query)
	}
	if !caseSensitive {
		expr = "(?i)" + expr
	}
	return regexp.Compile(expr)
}

func clampWindow(total, start, end int) (int, int) {
	lo := 0
	if start > 1 {
		lo = start - 1
	}
	if lo >= total {
		lo = total - 1
	}
	hi := total
	if end > 0 && end < hi {
		hi = end
	}
	if hi < lo {
		hi = lo + 1
	}
	return lo, hi
}

func formatLines(lines []string, first int, numbered bool) string {
	if !numbered {
		return strings.Join(lines, "\n")
	}
	var sb strings.Builder
	for i, l := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		fmt.Fprintf(&sb, "%5d| %s", first+i, l)
	}
	return sb.String()
}

func trimLine(s string, limit int) string {
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "..."
}
