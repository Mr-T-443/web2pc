package cache

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	maxCachedFileBytes = 4 * 1024 * 1024
	maxTreeFiles       = 8000
	sweepInterval      = 5 * time.Second
	debounceInterval   = 60 * time.Millisecond
)

var SkipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	".venv":        true,
	"__pycache__":  true,
	"dist":         true,
	"build":        true,
	".next":        true,
	"target":       true,
}

type FileSnapshot struct {
	Raw      []byte
	IsBinary bool
	Lines    []string
	Size     int64
	MtimeNs  int64
	SHA256   string
}

type HotFile struct {
	Path  string `json:"path"`
	Hits  int64  `json:"hits"`
	Bytes int64  `json:"bytes"`
}

type Metrics struct {
	FilesCached       int       `json:"files"`
	DirsCached        int       `json:"dirs"`
	TreeRoots         int       `json:"trees"`
	BytesUsed         int64     `json:"bytes_used"`
	BytesCap          int64     `json:"bytes_cap"`
	Hits              int64     `json:"hits"`
	Misses            int64     `json:"misses"`
	HitRatePct        int       `json:"hit_rate"`
	Evictions         int64     `json:"evictions"`
	AutoInvalidations int64     `json:"auto_invalidations"`
	ManualRefreshes   int64     `json:"manual_refreshes"`
	AvgHitUs          int64     `json:"avg_hit_us"`
	AvgMissUs         int64     `json:"avg_miss_us"`
	WatcherActive     bool      `json:"watcher_active"`
	HotFiles          []HotFile `json:"hot_files"`
}

type fileNode struct {
	key  string
	snap FileSnapshot
	hits int64
}

type dirEntry struct {
	mtimeNs int64
	text    string
}

type treeEntry struct {
	mtimeNs int64
	files   []string
}

type WorkspaceCache struct {
	mu                sync.RWMutex
	capBytes          int64
	usedBytes         int64
	lru               *list.List
	files             map[string]*list.Element
	dirs              map[string]dirEntry
	trees             map[string]treeEntry
	hits              int64
	misses            int64
	evictions         int64
	autoInvalidations int64
	manualRefreshes   int64
	hitNsTotal        int64
	missNsTotal       int64

	watcher       *fsnotify.Watcher
	watchRoot     string
	stopCh        chan struct{}
	onAutoRefresh func(count int)
}

func New(cacheMB int, onAutoRefresh func(int)) *WorkspaceCache {
	if cacheMB <= 0 {
		cacheMB = 64
	}
	return &WorkspaceCache{
		capBytes:      int64(cacheMB) * 1024 * 1024,
		lru:           list.New(),
		files:         make(map[string]*list.Element),
		dirs:          make(map[string]dirEntry),
		trees:         make(map[string]treeEntry),
		onAutoRefresh: onAutoRefresh,
	}
}

func (c *WorkspaceCache) StartWatcher(root string) error {
	c.StopWatcher()
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.watcher = w
	c.watchRoot = root
	c.stopCh = make(chan struct{})
	stopCh := c.stopCh
	c.mu.Unlock()

	c.addWatchTree(w, root)
	go c.watchLoop(w, stopCh)
	return nil
}

func (c *WorkspaceCache) StopWatcher() {
	c.mu.Lock()
	stop := c.stopCh
	w := c.watcher
	c.stopCh = nil
	c.watcher = nil
	c.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	if w != nil {
		_ = w.Close()
	}
}

func (c *WorkspaceCache) GetFile(path string, forceRefresh bool, maxBytes int64) (FileSnapshot, bool, error) {
	t0 := time.Now()
	st, err := os.Stat(path)
	if err != nil {
		return FileSnapshot{}, false, err
	}
	if st.IsDir() {
		return FileSnapshot{}, false, fmt.Errorf("%s is a directory", path)
	}
	if maxBytes > 0 && st.Size() > maxBytes {
		return FileSnapshot{}, false, fmt.Errorf("file too large (%d bytes, limit %d)", st.Size(), maxBytes)
	}
	mtimeNs := st.ModTime().UnixNano()

	if !forceRefresh {
		if snap, ok := c.tryFileHit(path, mtimeNs, st.Size(), t0); ok {
			return snap, true, nil
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return FileSnapshot{}, false, err
	}
	snap := buildFileSnapshot(raw, st.Size(), mtimeNs)
	c.storeFile(path, snap, time.Since(t0).Nanoseconds())
	return snap, false, nil
}

func (c *WorkspaceCache) tryFileHit(path string, mtimeNs, size int64, t0 time.Time) (FileSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.files[path]
	if !ok {
		return FileSnapshot{}, false
	}
	node := el.Value.(*fileNode)
	if node.snap.MtimeNs != mtimeNs || node.snap.Size != size {
		return FileSnapshot{}, false
	}
	c.lru.MoveToFront(el)
	node.hits++
	c.hits++
	c.hitNsTotal += time.Since(t0).Nanoseconds()
	return node.snap, true
}

func (c *WorkspaceCache) storeFile(path string, snap FileSnapshot, elapsedNs int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.misses++
	c.missNsTotal += elapsedNs
	if snap.Size > maxCachedFileBytes {
		return
	}
	c.removeFileLocked(path)
	for c.lru.Len() > 0 && c.usedBytes+snap.Size > c.capBytes {
		back := c.lru.Back()
		old := back.Value.(*fileNode)
		c.lru.Remove(back)
		delete(c.files, old.key)
		c.usedBytes -= old.snap.Size
		c.evictions++
	}
	el := c.lru.PushFront(&fileNode{key: path, snap: snap, hits: 1})
	c.files[path] = el
	c.usedBytes += snap.Size
}

func (c *WorkspaceCache) GetDir(path string, forceRefresh bool, buildFn func() (string, error)) (string, bool, error) {
	t0 := time.Now()
	st, err := os.Stat(path)
	if err != nil {
		return "", false, err
	}
	mtimeNs := st.ModTime().UnixNano()
	if !forceRefresh {
		c.mu.Lock()
		if ent, ok := c.dirs[path]; ok && ent.mtimeNs == mtimeNs {
			c.hits++
			c.hitNsTotal += time.Since(t0).Nanoseconds()
			c.mu.Unlock()
			return ent.text, true, nil
		}
		c.mu.Unlock()
	}
	txt, err := buildFn()
	if err != nil {
		return "", false, err
	}
	c.mu.Lock()
	c.misses++
	c.missNsTotal += time.Since(t0).Nanoseconds()
	c.dirs[path] = dirEntry{mtimeNs: mtimeNs, text: txt}
	c.mu.Unlock()
	return txt, false, nil
}

func (c *WorkspaceCache) GetTree(root string, forceRefresh bool, buildFn func() ([]string, error)) ([]string, bool, error) {
	t0 := time.Now()
	st, err := os.Stat(root)
	if err != nil {
		return nil, false, err
	}
	mtimeNs := st.ModTime().UnixNano()
	if !forceRefresh {
		c.mu.Lock()
		if ent, ok := c.trees[root]; ok && ent.mtimeNs == mtimeNs {
			c.hits++
			c.hitNsTotal += time.Since(t0).Nanoseconds()
			out := slices.Clone(ent.files)
			c.mu.Unlock()
			return out, true, nil
		}
		c.mu.Unlock()
	}
	files, err := buildFn()
	if err != nil {
		return nil, false, err
	}
	c.mu.Lock()
	c.misses++
	c.missNsTotal += time.Since(t0).Nanoseconds()
	c.trees[root] = treeEntry{mtimeNs: mtimeNs, files: slices.Clone(files)}
	c.mu.Unlock()
	return files, false, nil
}

func (c *WorkspaceCache) InvalidatePath(path string) {
	parent := filepath.Dir(path)
	c.mu.Lock()
	c.removeFileLocked(path)
	delete(c.dirs, path)
	if parent != "" {
		delete(c.dirs, parent)
	}
	clear(c.trees)
	c.mu.Unlock()
}

func (c *WorkspaceCache) RefreshAll(root string, warm bool) {
	c.mu.Lock()
	c.lru.Init()
	clear(c.files)
	clear(c.dirs)
	clear(c.trees)
	c.usedBytes = 0
	c.manualRefreshes++
	c.mu.Unlock()

	if warm && root != "" {
		c.warmWorkspace(root)
	}
}

func (c *WorkspaceCache) warmWorkspace(root string) {
	var list []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (SkipDirs[name] || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasPrefix(name, ".") {
			list = append(list, p)
		}
		if len(list) >= 150 {
			return filepath.SkipAll
		}
		return nil
	})
	for _, f := range list {
		_, _, _ = c.GetFile(f, false, 512*1024)
	}
}

func (c *WorkspaceCache) SweepStale() int {
	fKeys, fMeta, dMeta, tMeta := c.snapshotMeta()
	staleFiles := findStaleFiles(fKeys, fMeta)
	staleDirs := findStaleDirs(dMeta)
	staleTrees := findStaleDirs(tMeta)
	if len(staleFiles) == 0 && len(staleDirs) == 0 && len(staleTrees) == 0 {
		return 0
	}
	return c.evictStale(staleFiles, staleDirs, staleTrees)
}

func (c *WorkspaceCache) snapshotMeta() ([]string, map[string][2]int64, map[string]int64, map[string]int64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	fKeys := make([]string, 0, len(c.files))
	fMeta := make(map[string][2]int64, len(c.files))
	for k, el := range c.files {
		n := el.Value.(*fileNode)
		fKeys = append(fKeys, k)
		fMeta[k] = [2]int64{n.snap.MtimeNs, n.snap.Size}
	}
	dMeta := make(map[string]int64, len(c.dirs))
	for k, v := range c.dirs {
		dMeta[k] = v.mtimeNs
	}
	tMeta := make(map[string]int64, len(c.trees))
	for k, v := range c.trees {
		tMeta[k] = v.mtimeNs
	}
	return fKeys, fMeta, dMeta, tMeta
}

func (c *WorkspaceCache) evictStale(staleFiles, staleDirs, staleTrees []string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := 0
	for _, p := range staleFiles {
		if c.removeFileLocked(p) {
			changed++
		}
	}
	for _, p := range staleDirs {
		if _, ok := c.dirs[p]; ok {
			delete(c.dirs, p)
			changed++
		}
	}
	for _, r := range staleTrees {
		if _, ok := c.trees[r]; ok {
			delete(c.trees, r)
			changed++
		}
	}
	if len(staleFiles) > 0 {
		clear(c.trees)
	}
	c.autoInvalidations += int64(changed)
	return changed
}

func (c *WorkspaceCache) Stats() Metrics {
	c.mu.RLock()
	defer c.mu.RUnlock()
	total := c.hits + c.misses
	rate := 0
	if total > 0 {
		rate = int((c.hits * 100) / total)
	}
	var avgHit, avgMiss int64
	if c.hits > 0 {
		avgHit = (c.hitNsTotal / c.hits) / 1000
	}
	if c.misses > 0 {
		avgMiss = (c.missNsTotal / c.misses) / 1000
	}
	hot := c.topHotLocked(8)
	return Metrics{
		FilesCached:       len(c.files),
		DirsCached:        len(c.dirs),
		TreeRoots:         len(c.trees),
		BytesUsed:         c.usedBytes,
		BytesCap:          c.capBytes,
		Hits:              c.hits,
		Misses:            c.misses,
		HitRatePct:        rate,
		Evictions:         c.evictions,
		AutoInvalidations: c.autoInvalidations,
		ManualRefreshes:   c.manualRefreshes,
		AvgHitUs:          avgHit,
		AvgMissUs:         avgMiss,
		WatcherActive:     c.watcher != nil,
		HotFiles:          hot,
	}
}

func (c *WorkspaceCache) topHotLocked(limit int) []HotFile {
	out := make([]HotFile, 0, len(c.files))
	for _, el := range c.files {
		n := el.Value.(*fileNode)
		out = append(out, HotFile{Path: filepath.Base(n.key), Hits: n.hits, Bytes: n.snap.Size})
	}
	slices.SortFunc(out, func(a, b HotFile) int { return int(b.Hits - a.Hits) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (c *WorkspaceCache) removeFileLocked(path string) bool {
	el, ok := c.files[path]
	if !ok {
		return false
	}
	n := el.Value.(*fileNode)
	c.lru.Remove(el)
	delete(c.files, path)
	c.usedBytes -= n.snap.Size
	return true
}

func (c *WorkspaceCache) addWatchTree(w *fsnotify.Watcher, root string) {
	count := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if p != root && (SkipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if count >= 512 {
			return filepath.SkipAll
		}
		if w.Add(p) == nil {
			count++
		}
		return nil
	})
}

func (c *WorkspaceCache) flushPendingWatch(w *fsnotify.Watcher, pending map[string]struct{}) {
	if len(pending) == 0 {
		return
	}
	n := len(pending)
	for p := range pending {
		c.InvalidatePath(p)
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			_ = w.Add(p)
		}
	}
	clear(pending)
	c.mu.Lock()
	c.autoInvalidations += int64(n)
	c.mu.Unlock()
	if c.onAutoRefresh != nil {
		c.onAutoRefresh(n)
	}
}

func (c *WorkspaceCache) watchLoop(w *fsnotify.Watcher, stopCh <-chan struct{}) {
	sweep := time.NewTicker(sweepInterval)
	defer sweep.Stop()
	var timer *time.Timer
	pending := make(map[string]struct{})
	var timerCh <-chan time.Time

	for {
		select {
		case <-stopCh:
			stopTimer(timer)
			return
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			pending[ev.Name] = struct{}{}
			timer, timerCh = resetDebounce(timer)
		case <-timerCh:
			timer, timerCh = nil, nil
			c.flushPendingWatch(w, pending)
		case <-sweep.C:
			if n := c.SweepStale(); n > 0 && c.onAutoRefresh != nil {
				c.onAutoRefresh(n)
			}
		case <-w.Errors:
		}
	}
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}

func resetDebounce(t *time.Timer) (*time.Timer, <-chan time.Time) {
	if t == nil {
		t = time.NewTimer(debounceInterval)
	} else {
		t.Reset(debounceInterval)
	}
	return t, t.C
}

func buildFileSnapshot(raw []byte, size, mtimeNs int64) FileSnapshot {
	bin := isBinaryBytes(raw)
	sum := sha256.Sum256(raw)
	var lines []string
	if !bin {
		lines = splitLines(string(raw))
	}
	return FileSnapshot{
		Raw:      raw,
		IsBinary: bin,
		Lines:    lines,
		Size:     size,
		MtimeNs:  mtimeNs,
		SHA256:   hex.EncodeToString(sum[:]),
	}
}

func findStaleFiles(keys []string, meta map[string][2]int64) []string {
	var stale []string
	for _, k := range keys {
		want := meta[k]
		st, err := os.Stat(k)
		if err != nil || st.ModTime().UnixNano() != want[0] || st.Size() != want[1] {
			stale = append(stale, k)
		}
	}
	return stale
}

func findStaleDirs(meta map[string]int64) []string {
	var stale []string
	for k, want := range meta {
		st, err := os.Stat(k)
		if err != nil || st.ModTime().UnixNano() != want {
			stale = append(stale, k)
		}
	}
	return stale
}

func isBinaryBytes(b []byte) bool {
	if len(b) > 8192 {
		b = b[:8192]
	}
	return bytes.IndexByte(b, 0) >= 0
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}
