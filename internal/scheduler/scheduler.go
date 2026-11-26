// Package scheduler provides bounded worker pools, deadlock-free per-path locks,
// and dependency-aware DAG execution for concurrent MCP operations.
package scheduler

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	DefaultMaxConcurrency = 8
	MinConcurrency        = 1
	MaxConcurrencyLimit   = 32
)

// ClampConcurrency normalizes a concurrency limit to [1, 32] (default 8).
func ClampConcurrency(n int) int {
	if n <= 0 {
		return DefaultMaxConcurrency
	}
	return max(MinConcurrency, min(n, MaxConcurrencyLimit))
}

// PathLocker serializes concurrent mutating operations that target the same path
// while allowing operations on distinct paths to execute concurrently.
type PathLocker struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// NewPathLocker constructs a PathLocker.
func NewPathLocker() *PathLocker {
	return &PathLocker{locks: make(map[string]*sync.Mutex)}
}

// Lock acquires mutexes for all non-empty paths in sorted order to prevent deadlocks,
// returning an unlock function that releases them in reverse order.
func (pl *PathLocker) Lock(paths ...string) func() {
	uniq := uniqueSortedPaths(paths)
	if len(uniq) == 0 {
		return func() {}
	}
	acquired := make([]*sync.Mutex, 0, len(uniq))
	for _, p := range uniq {
		m := pl.mutexFor(p)
		m.Lock()
		acquired = append(acquired, m)
	}
	return func() {
		for i := len(acquired) - 1; i >= 0; i-- {
			acquired[i].Unlock()
		}
	}
}

func (pl *PathLocker) mutexFor(path string) *sync.Mutex {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	m, ok := pl.locks[path]
	if !ok {
		m = &sync.Mutex{}
		pl.locks[path] = m
	}
	return m
}

func uniqueSortedPaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// RunPool executes fn for every item in items using at most limit concurrent goroutines,
// preserving the original index order in the returned slice.
func RunPool[T any, R any](ctx context.Context, limit int, items []T, fn func(context.Context, int, T) R) []R {
	results := make([]R, len(items))
	if len(items) == 0 {
		return results
	}
	workers := min(ClampConcurrency(limit), len(items))
	jobs := make(chan int, len(items))
	for i := range items {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				results[idx] = fn(ctx, idx, items[idx])
			}
		}()
	}
	wg.Wait()
	return results
}

// Step describes a unit of work in a dependency-aware DAG.
type Step struct {
	ID        string
	DependsOn []string
	Fn        func(context.Context) (string, error)
}

// StepResult captures the outcome and timing of a single DAG step.
type StepResult struct {
	ID         string `json:"id"`
	Status     string `json:"status"` // ok | error | skipped | cancelled
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

type dagNode struct {
	idx       int
	step      Step
	remaining int
	children  []int
}

// ValidateDAG checks for empty IDs, duplicate IDs, missing dependencies, and cycles.
func ValidateDAG(steps []Step) error {
	if len(steps) == 0 {
		return fmt.Errorf("batch requires at least 1 step")
	}
	idxByID, err := indexSteps(steps)
	if err != nil {
		return err
	}
	adj, indeg, err := buildGraph(steps, idxByID)
	if err != nil {
		return err
	}
	return checkAcyclic(len(steps), adj, indeg)
}

func indexSteps(steps []Step) (map[string]int, error) {
	idxByID := make(map[string]int, len(steps))
	for i, s := range steps {
		if strings.TrimSpace(s.ID) == "" {
			return nil, fmt.Errorf("step[%d] missing id", i)
		}
		if _, dup := idxByID[s.ID]; dup {
			return nil, fmt.Errorf("duplicate step id %q", s.ID)
		}
		idxByID[s.ID] = i
	}
	return idxByID, nil
}

func buildGraph(steps []Step, idxByID map[string]int) ([][]int, []int, error) {
	adj := make([][]int, len(steps))
	indeg := make([]int, len(steps))
	for i, s := range steps {
		for _, dep := range s.DependsOn {
			di, ok := idxByID[dep]
			if !ok {
				return nil, nil, fmt.Errorf("step %q depends on unknown id %q", s.ID, dep)
			}
			adj[di] = append(adj[di], i)
			indeg[i]++
		}
	}
	return adj, indeg, nil
}

func checkAcyclic(n int, adj [][]int, indeg []int) error {
	q := make([]int, 0, n)
	for i, d := range indeg {
		if d == 0 {
			q = append(q, i)
		}
	}
	visited := 0
	for len(q) > 0 {
		cur := q[0]
		q = q[1:]
		visited++
		for _, nxt := range adj[cur] {
			indeg[nxt]--
			if indeg[nxt] == 0 {
				q = append(q, nxt)
			}
		}
	}
	if visited != n {
		return fmt.Errorf("dependency cycle detected in batch steps")
	}
	return nil
}

type dagRunner struct {
	ctx      context.Context
	cancel   context.CancelFunc
	failFast bool
	nodes    []dagNode
	results  []StepResult
	doneCh   chan int
	sem      chan struct{}
	aborted  bool
}

// RunDAG executes independent steps concurrently up to limit while preserving
// dependency order. Failed dependencies mark downstream steps as skipped.
func RunDAG(ctx context.Context, limit int, failFast bool, steps []Step) ([]StepResult, error) {
	if err := ValidateDAG(steps); err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	r := newDAGRunner(runCtx, cancel, limit, failFast, steps)
	return r.execute(), nil
}

func newDAGRunner(ctx context.Context, cancel context.CancelFunc, limit int, failFast bool, steps []Step) *dagRunner {
	idxByID, _ := indexSteps(steps)
	nodes := make([]dagNode, len(steps))
	for i, s := range steps {
		nodes[i] = dagNode{idx: i, step: s, remaining: len(s.DependsOn)}
	}
	for i, s := range steps {
		for _, dep := range s.DependsOn {
			di := idxByID[dep]
			nodes[di].children = append(nodes[di].children, i)
		}
	}
	return &dagRunner{
		ctx:      ctx,
		cancel:   cancel,
		failFast: failFast,
		nodes:    nodes,
		results:  make([]StepResult, len(steps)),
		doneCh:   make(chan int, len(steps)),
		sem:      make(chan struct{}, ClampConcurrency(limit)),
	}
}

func (r *dagRunner) execute() []StepResult {
	completed := 0
	for i := range r.nodes {
		if r.nodes[i].remaining == 0 {
			r.launch(i)
		}
	}
	for completed < len(r.nodes) {
		idx := <-r.doneCh
		completed++
		r.onNodeDone(idx)
	}
	return r.results
}

func (r *dagRunner) launch(idx int) {
	n := r.nodes[idx]
	go func() {
		defer func() { r.doneCh <- idx }()
		if r.aborted || r.ctx.Err() != nil {
			r.results[idx] = StepResult{ID: n.step.ID, Status: "cancelled", Error: "cancelled"}
			return
		}
		select {
		case r.sem <- struct{}{}:
			defer func() { <-r.sem }()
		case <-r.ctx.Done():
			r.results[idx] = StepResult{ID: n.step.ID, Status: "cancelled", Error: r.ctx.Err().Error()}
			return
		}
		r.results[idx] = runStepSafely(r.ctx, n.step)
	}()
}

func (r *dagRunner) onNodeDone(idx int) {
	failed := r.results[idx].Status != "ok"
	if failed && r.failFast && !r.aborted {
		r.aborted = true
		r.cancel()
	}
	for _, child := range r.nodes[idx].children {
		if failed {
			r.nodes[child].remaining = -1
			r.results[child] = StepResult{ID: r.nodes[child].step.ID, Status: "skipped", Error: "dependency failed"}
			r.doneCh <- child
			continue
		}
		if r.nodes[child].remaining > 0 {
			r.nodes[child].remaining--
			if r.nodes[child].remaining == 0 {
				r.launch(child)
			}
		}
	}
}

func runStepSafely(ctx context.Context, s Step) (res StepResult) {
	t0 := time.Now()
	res.ID = s.ID
	defer func() {
		res.DurationMs = time.Since(t0).Milliseconds()
		if rec := recover(); rec != nil {
			res.Status = "error"
			res.Error = fmt.Sprintf("panic: %v", rec)
		}
	}()
	out, err := s.Fn(ctx)
	if err != nil {
		res.Status = "error"
		res.Error = err.Error()
		res.Output = out
		return res
	}
	res.Status = "ok"
	res.Output = out
	return res
}
