package scheduler

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunPoolBoundsAndOrder(t *testing.T) {
	var cur, peak atomic.Int32
	items := []int{10, 20, 30, 40, 50, 60}
	out := RunPool(context.Background(), 3, items, func(_ context.Context, _ int, v int) int {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		cur.Add(-1)
		return v * 2
	})
	if peak.Load() > 3 || peak.Load() < 2 {
		t.Fatalf("expected peak concurrency in [2,3], got %d", peak.Load())
	}
	for i, v := range items {
		if out[i] != v*2 {
			t.Fatalf("out[%d]=%d want %d", i, out[i], v*2)
		}
	}
}

func TestPathLockerSerializesSamePath(t *testing.T) {
	pl := NewPathLocker()
	var active atomic.Int32
	items := []string{"a.txt", "a.txt", "a.txt", "a.txt"}
	_ = RunPool(context.Background(), 4, items, func(_ context.Context, _ int, p string) struct{} {
		unlock := pl.Lock(p)
		defer unlock()
		if active.Add(1) != 1 {
			t.Errorf("concurrent access to locked path %s", p)
		}
		time.Sleep(10 * time.Millisecond)
		active.Add(-1)
		return struct{}{}
	})
}

func TestRunDAGDependenciesAndSkip(t *testing.T) {
	steps := []Step{
		{ID: "a", Fn: func(context.Context) (string, error) { return "ok-a", nil }},
		{ID: "b", Fn: func(context.Context) (string, error) { return "", errors.New("boom") }},
		{ID: "c", DependsOn: []string{"a"}, Fn: func(context.Context) (string, error) { return "ok-c", nil }},
		{ID: "d", DependsOn: []string{"b"}, Fn: func(context.Context) (string, error) { return "never", nil }},
	}
	res, err := RunDAG(context.Background(), 4, false, steps)
	if err != nil {
		t.Fatalf("RunDAG error: %v", err)
	}
	if res[0].Status != "ok" || res[1].Status != "error" || res[2].Status != "ok" || res[3].Status != "skipped" {
		t.Fatalf("unexpected DAG results: %+v", res)
	}
}

func TestValidateDAGRejectsCycle(t *testing.T) {
	err := ValidateDAG([]Step{
		{ID: "a", DependsOn: []string{"b"}},
		{ID: "b", DependsOn: []string{"a"}},
	})
	if err == nil {
		t.Fatal("expected cycle error")
	}
}
