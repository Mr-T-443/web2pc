package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"web2pc/internal/execx"
	"web2pc/internal/fsops"
	"web2pc/internal/safety"
	"web2pc/internal/scheduler"
	"web2pc/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// WriteBatchItem describes a single file operation inside a parallel write(files=[...]) call.
type WriteBatchItem struct {
	Path    string           `json:"path" jsonschema:"Target file path"`
	Content *string          `json:"content,omitempty" jsonschema:"Full file content or line patch text"`
	Old     string           `json:"old,omitempty" jsonschema:"Exact snippet to replace"`
	New     *string          `json:"new,omitempty" jsonschema:"Replacement snippet"`
	Edits   []fsops.TextEdit `json:"edits,omitempty" jsonschema:"Batch search-and-replace edits"`
	Start   int              `json:"start,omitempty" jsonschema:"1-based start line for patch"`
	End     int              `json:"end,omitempty" jsonschema:"1-based end line"`
	Append  bool             `json:"append,omitempty" jsonschema:"Append content to end of file"`
	DryRun  bool             `json:"dry_run,omitempty" jsonschema:"Preview unified diff without writing"`
}

// BatchStep describes one step in a dependency-aware batch(steps=[...]) call.
type BatchStep struct {
	ID        string         `json:"id" jsonschema:"Unique step ID"`
	Tool      string         `json:"tool" jsonschema:"read | write | search | manage | exec"`
	Args      map[string]any `json:"args" jsonschema:"JSON arguments object for the tool"`
	DependsOn []string       `json:"depends_on,omitempty" jsonschema:"Step IDs that must succeed first"`
}

type batchInput struct {
	Steps    []BatchStep `json:"steps" jsonschema:"Steps to run; independent steps execute concurrently"`
	FailFast bool        `json:"fail_fast,omitempty" jsonschema:"Stop launching new steps on first failure"`
}

func (s *Server) handleRead(ctx context.Context, in readInput) (*mcp.CallToolResult, any, error) {
	if len(in.Paths) == 0 {
		p := fsops.ReadParams{
			Path: in.Path, Start: in.Start, End: in.End, Numbered: in.Numbered,
			Tree: in.Tree, Depth: in.Depth, Info: in.Info, DiffWith: in.DiffWith, Refresh: in.Refresh,
		}
		return s.runTool(ctx, "read", in.Path, in, false, nil, func() (string, bool, error) {
			return s.fs.Read(ctx, p)
		})
	}
	return s.runBatchRead(ctx, in)
}

func (s *Server) runBatchRead(ctx context.Context, in readInput) (*mcp.CallToolResult, any, error) {
	target := fmt.Sprintf("batch(%d paths)", len(in.Paths))
	return s.runTool(ctx, "read", target, in, false, nil, func() (string, bool, error) {
		limit := s.store.Get().MaxConcurrency
		t0 := time.Now()
		s.hub.Log(telemetry.LevelDebug, "CONC", "read batch start count=%d workers=%d", len(in.Paths), limit)
		type itemRes struct {
			path string
			out  string
			hit  bool
			err  error
		}
		res := scheduler.RunPool(ctx, limit, in.Paths, func(c context.Context, _ int, p string) itemRes {
			if blk := s.checkSafetyItem("read", p, false, readInput{Path: p}); blk != "" {
				return itemRes{path: p, err: fmt.Errorf("%s", blk)}
			}
			rp := fsops.ReadParams{
				Path: p, Start: in.Start, End: in.End, Numbered: in.Numbered,
				Tree: in.Tree, Depth: in.Depth, Info: in.Info, DiffWith: in.DiffWith, Refresh: in.Refresh,
			}
			out, hit, err := s.fs.Read(c, rp)
			return itemRes{path: p, out: out, hit: hit, err: err}
		})
		var sb strings.Builder
		anyHit, errs := false, 0
		for _, r := range res {
			if r.hit {
				anyHit = true
			}
			if r.err != nil {
				errs++
				fmt.Fprintf(&sb, "=== %s [ERR] ===\n%s\n\n", r.path, r.err.Error())
				continue
			}
			fmt.Fprintf(&sb, "=== %s ===\n%s\n", r.path, r.out)
		}
		s.hub.Log(telemetry.LevelDebug, "CONC", "read batch done count=%d errs=%d (%dms)", len(in.Paths), errs, time.Since(t0).Milliseconds())
		return sb.String(), anyHit, nil
	})
}

func (s *Server) handleWrite(ctx context.Context, in writeInput) (*mcp.CallToolResult, any, error) {
	if len(in.Files) == 0 {
		p := fsops.WriteParams{
			Path: in.Path, Content: in.Content, Old: in.Old, New: in.New,
			Edits: in.Edits, Start: in.Start, End: in.End, Append: in.Append, DryRun: in.DryRun,
		}
		return s.runTool(ctx, "write", in.Path, in, !in.DryRun,
			func() (string, string, string, error) { return s.fs.PreviewWrite(p) },
			func() (string, bool, error) {
				unlock := s.pathLock.Lock(s.resolveForSafety(in.Path))
				defer unlock()
				out, err := s.fs.Write(p)
				return out, false, err
			})
	}
	return s.runBatchWrite(ctx, in)
}

func (s *Server) runBatchWrite(ctx context.Context, in writeInput) (*mcp.CallToolResult, any, error) {
	mut := false
	for _, f := range in.Files {
		if !f.DryRun {
			mut = true
			break
		}
	}
	if blk := s.preflightWriteBatch(in.Files); blk != nil {
		return blk, nil, nil
	}
	target := fmt.Sprintf("batch(%d files)", len(in.Files))
	return s.runTool(ctx, "write", target, in, mut,
		func() (string, string, string, error) {
			return target, fmt.Sprintf("Write %d files", len(in.Files)), previewWriteBatch(in.Files), nil
		},
		func() (string, bool, error) {
			return s.execWriteBatch(ctx, in.Files)
		})
}

func (s *Server) preflightWriteBatch(files []WriteBatchItem) *mcp.CallToolResult {
	for _, f := range files {
		if blk := s.checkSafetyItem("write", f.Path, !f.DryRun, writeInput{Path: f.Path}); blk != "" {
			return errResult(blk)
		}
	}
	return nil
}

func previewWriteBatch(files []WriteBatchItem) string {
	var sb strings.Builder
	for _, f := range files {
		fmt.Fprintf(&sb, "- %s (dry_run=%v)\n", f.Path, f.DryRun)
	}
	return sb.String()
}

func (s *Server) execWriteBatch(ctx context.Context, files []WriteBatchItem) (string, bool, error) {
	limit := s.store.Get().MaxConcurrency
	t0 := time.Now()
	s.hub.Log(telemetry.LevelInfo, "CONC", "write batch start files=%d workers=%d", len(files), limit)
	type writeRes struct {
		path string
		out  string
		err  error
		ms   int64
	}
	res := scheduler.RunPool(ctx, limit, files, func(_ context.Context, _ int, f WriteBatchItem) writeRes {
		st := time.Now()
		unlock := s.pathLock.Lock(s.resolveForSafety(f.Path))
		defer unlock()
		out, err := s.fs.Write(fsops.WriteParams{
			Path: f.Path, Content: f.Content, Old: f.Old, New: f.New,
			Edits: f.Edits, Start: f.Start, End: f.End, Append: f.Append, DryRun: f.DryRun,
		})
		return writeRes{path: f.Path, out: out, err: err, ms: time.Since(st).Milliseconds()}
	})
	var sb strings.Builder
	errs := 0
	for _, r := range res {
		if r.err != nil {
			errs++
			fmt.Fprintf(&sb, "[ERR] %s (%dms): %s\n", r.path, r.ms, r.err.Error())
			continue
		}
		fmt.Fprintf(&sb, "[OK]  %s (%dms): %s\n", r.path, r.ms, r.out)
	}
	s.hub.Log(telemetry.LevelInfo, "CONC", "write batch done files=%d errs=%d (%dms)", len(files), errs, time.Since(t0).Milliseconds())
	if errs == len(files) && errs > 0 {
		return "", false, fmt.Errorf("%s", sb.String())
	}
	return sb.String(), false, nil
}

func (s *Server) handleExec(ctx context.Context, in execInput) (*mcp.CallToolResult, any, error) {
	if len(in.Cmds) == 0 {
		return s.runSingleExec(ctx, in)
	}
	return s.runBatchExec(ctx, in)
}

func (s *Server) runSingleExec(ctx context.Context, in execInput) (*mcp.CallToolResult, any, error) {
	p := execx.ExecParams{
		Cmd: in.Cmd, Action: in.Action, ID: in.ID, Input: in.Input,
		TimeoutSec: in.TimeoutSec, WaitMs: in.WaitMs, PTY: in.PTY, Dir: in.Dir,
		Profile: in.Profile, Host: in.Host, User: in.User, Port: in.Port,
		Password: in.Password, KeyPath: in.KeyPath, InsecureHostKey: in.InsecureHostKey,
	}
	act := strings.ToLower(strings.TrimSpace(in.Action))
	mut := act != "read" && act != "list"
	target := in.Cmd
	if target == "" {
		target = act + " " + in.ID
	}
	return s.runTool(ctx, "exec", target, in, mut,
		func() (string, string, string, error) { return target, "Execute " + target, "$ " + target, nil },
		func() (string, bool, error) {
			out, err := s.exec.Execute(ctx, p, s.store.Get().ProjectRoot)
			if err == nil && mut {
				s.cache.RefreshAll("", false)
			}
			return out, false, err
		})
}

func (s *Server) runBatchExec(ctx context.Context, in execInput) (*mcp.CallToolResult, any, error) {
	for _, cmd := range in.Cmds {
		if blk := s.checkSafetyItem("exec", cmd, true, execInput{Cmd: cmd}); blk != "" {
			return errResult(blk), nil, nil
		}
	}
	target := fmt.Sprintf("batch(%d cmds)", len(in.Cmds))
	return s.runTool(ctx, "exec", target, in, true,
		func() (string, string, string, error) {
			return target, fmt.Sprintf("Execute %d commands", len(in.Cmds)), "$ " + strings.Join(in.Cmds, "\n$ "), nil
		},
		func() (string, bool, error) {
			return s.execBatchCommands(ctx, in)
		})
}

func (s *Server) execBatchCommands(ctx context.Context, in execInput) (string, bool, error) {
	limit := s.store.Get().MaxConcurrency
	t0 := time.Now()
	s.hub.Log(telemetry.LevelInfo, "CONC", "exec batch start cmds=%d workers=%d", len(in.Cmds), limit)
	type cmdRes struct {
		cmd string
		out string
		err error
		ms  int64
	}
	res := scheduler.RunPool(ctx, limit, in.Cmds, func(c context.Context, _ int, cmd string) cmdRes {
		st := time.Now()
		out, err := s.exec.Execute(c, execx.ExecParams{
			Cmd: cmd, TimeoutSec: in.TimeoutSec, Dir: in.Dir,
			Profile: in.Profile, Host: in.Host, User: in.User, Port: in.Port,
			Password: in.Password, KeyPath: in.KeyPath, InsecureHostKey: in.InsecureHostKey,
		}, s.store.Get().ProjectRoot)
		return cmdRes{cmd: cmd, out: out, err: err, ms: time.Since(st).Milliseconds()}
	})
	s.cache.RefreshAll("", false)
	var sb strings.Builder
	errs := 0
	for _, r := range res {
		if r.err != nil {
			errs++
			fmt.Fprintf(&sb, "=== $ %s [ERR %dms] ===\n%s\n%s\n\n", r.cmd, r.ms, r.err.Error(), r.out)
			continue
		}
		fmt.Fprintf(&sb, "=== $ %s [OK %dms] ===\n%s\n\n", r.cmd, r.ms, r.out)
	}
	s.hub.Log(telemetry.LevelInfo, "CONC", "exec batch done cmds=%d errs=%d (%dms)", len(in.Cmds), errs, time.Since(t0).Milliseconds())
	return sb.String(), false, nil
}

func (s *Server) handleBatch(ctx context.Context, in batchInput) (*mcp.CallToolResult, any, error) {
	steps, err := s.buildDAGSteps(in.Steps)
	if err != nil {
		return errResult(err.Error()), nil, nil
	}
	limit := s.store.Get().MaxConcurrency
	t0 := time.Now()
	s.hub.Log(telemetry.LevelInfo, "CONC", "DAG batch start steps=%d workers=%d fail_fast=%v", len(steps), limit, in.FailFast)
	results, err := scheduler.RunDAG(ctx, limit, in.FailFast, steps)
	if err != nil {
		return errResult(err.Error()), nil, nil
	}
	s.hub.Log(telemetry.LevelInfo, "CONC", "DAG batch done steps=%d (%dms)", len(steps), time.Since(t0).Milliseconds())
	out := formatBatchResults(results)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s.injectHostContext(ctx, out)}}}, nil, nil
}

func (s *Server) buildDAGSteps(raw []BatchStep) ([]scheduler.Step, error) {
	steps := make([]scheduler.Step, 0, len(raw))
	for _, st := range raw {
		stepCopy := st
		if _, err := s.dispatchBatchStep(context.Background(), stepCopy, true); err != nil {
			return nil, fmt.Errorf("step %q: %w", st.ID, err)
		}
		steps = append(steps, scheduler.Step{
			ID:        stepCopy.ID,
			DependsOn: stepCopy.DependsOn,
			Fn: func(c context.Context) (string, error) {
				return s.dispatchBatchStep(c, stepCopy, false)
			},
		})
	}
	if err := scheduler.ValidateDAG(steps); err != nil {
		return nil, err
	}
	return steps, nil
}

func (s *Server) dispatchBatchStep(ctx context.Context, st BatchStep, validateOnly bool) (string, error) {
	switch strings.ToLower(strings.TrimSpace(st.Tool)) {
	case "read":
		return runStepTyped(st.Args, validateOnly, func(in readInput) (*mcp.CallToolResult, any, error) {
			return s.handleRead(ctx, in)
		})
	case "search":
		return runStepTyped(st.Args, validateOnly, func(in searchInput) (*mcp.CallToolResult, any, error) {
			return s.runTool(ctx, "search", in.Query, in, false, nil, func() (string, bool, error) {
				out, hits, err := s.fs.Search(ctx, fsops.SearchParams(in))
				return out, hits > 0, err
			})
		})
	case "write":
		return runStepTyped(st.Args, validateOnly, func(in writeInput) (*mcp.CallToolResult, any, error) {
			return s.handleWrite(ctx, in)
		})
	case "manage":
		return runStepTyped(st.Args, validateOnly, func(in manageInput) (*mcp.CallToolResult, any, error) {
			return s.handleManage(ctx, in)
		})
	case "exec":
		return runStepTyped(st.Args, validateOnly, func(in execInput) (*mcp.CallToolResult, any, error) {
			return s.handleExec(ctx, in)
		})
	default:
		return "", fmt.Errorf("unsupported batch tool %q", st.Tool)
	}
}

func runStepTyped[T any](args map[string]any, validateOnly bool, fn func(T) (*mcp.CallToolResult, any, error)) (string, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	var in T
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", err
	}
	if validateOnly {
		return "", nil
	}
	return unwrapCallResult(fn(in))
}

func unwrapCallResult(res *mcp.CallToolResult, _ any, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if res == nil || len(res.Content) == 0 {
		return "", nil
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return "", nil
	}
	if res.IsError {
		return "", fmt.Errorf("%s", tc.Text)
	}
	return tc.Text, nil
}

func formatBatchResults(results []scheduler.StepResult) string {
	var sb strings.Builder
	for _, r := range results {
		fmt.Fprintf(&sb, "=== [%s] %s (%dms) ===\n", strings.ToUpper(r.Status), r.ID, r.DurationMs)
		if r.Error != "" {
			fmt.Fprintf(&sb, "Error: %s\n", r.Error)
		}
		if r.Output != "" {
			sb.WriteString(r.Output)
			if !strings.HasSuffix(r.Output, "\n") {
				sb.WriteByte('\n')
			}
		}
	}
	return sb.String()
}

func (s *Server) checkSafetyItem(tool, target string, mutating bool, args any) string {
	if s.safety == nil {
		return ""
	}
	v := s.safety.Evaluate(s.buildSafetyInput(tool, args, mutating))
	if v.Action == safety.ActionAllow {
		return ""
	}
	s.hub.RecordSafety(telemetry.SafetyEvent{
		Tool: tool, Action: string(v.Action), RuleID: v.RuleID,
		Category: v.Category, Target: target, Reason: v.Reason,
	})
	if v.Action == safety.ActionBlock {
		return "blocked by safety hook (" + v.RuleID + "): " + v.Reason
	}
	if v.Action == safety.ActionConfirm {
		st := s.store.Get()
		dec, err := s.gate.RequestApproval(context.Background(), "", tool, target, "SAFETY ESCALATION: "+v.Reason, target, "", time.Duration(st.ApprovalTimeoutSec)*time.Second)
		if err != nil || !dec.Approved {
			return "safety approval denied: " + v.Reason
		}
	}
	return ""
}
