package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"web2pc/internal/auth"
	"web2pc/internal/cache"
	"web2pc/internal/config"
	"web2pc/internal/execx"
	"web2pc/internal/fsops"
	"web2pc/internal/gate"
	"web2pc/internal/safety"
	"web2pc/internal/scheduler"
	"web2pc/internal/sysinfo"
	"web2pc/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	ServerName    = "web2pc"
	ServerVersion = "3.0.0"
	sessionTTL    = 30 * time.Minute
)

type ToolDescriptor struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Mode        string `json:"mode"`
}

type readInput struct {
	Path     string   `json:"path,omitempty" jsonschema:"File, dir, or https:// URL (default '.')"`
	Paths    []string `json:"paths,omitempty" jsonschema:"Batch read multiple paths concurrently in one call"`
	Start    int      `json:"start,omitempty" jsonschema:"1-based start line"`
	End      int      `json:"end,omitempty" jsonschema:"1-based end line"`
	Numbered *bool    `json:"numbered,omitempty" jsonschema:"Prefix line numbers (default true)"`
	Tree     bool     `json:"tree,omitempty" jsonschema:"Render directory tree"`
	Depth    int      `json:"depth,omitempty" jsonschema:"Tree max depth (default 4)"`
	Info     bool     `json:"info,omitempty" jsonschema:"Return metadata & SHA-256"`
	DiffWith string   `json:"diff_with,omitempty" jsonschema:"Compare against file path or HEAD"`
	Refresh  bool     `json:"refresh,omitempty" jsonschema:"Bypass cache and reload"`
}

type writeInput struct {
	Path    string           `json:"path,omitempty" jsonschema:"Target file path"`
	Files   []WriteBatchItem `json:"files,omitempty" jsonschema:"Batch write/edit multiple files concurrently in one call"`
	Content *string          `json:"content,omitempty" jsonschema:"Full file content (preferred) or line patch text"`
	Old     string           `json:"old,omitempty" jsonschema:"Exact snippet to replace"`
	New     *string          `json:"new,omitempty" jsonschema:"Replacement snippet"`
	Edits   []fsops.TextEdit `json:"edits,omitempty" jsonschema:"Batch search-and-replace edits"`
	Start   int              `json:"start,omitempty" jsonschema:"1-based start line for patch"`
	End     int              `json:"end,omitempty" jsonschema:"1-based end line (end < start inserts)"`
	Append  bool             `json:"append,omitempty" jsonschema:"Append content to end of file"`
	DryRun  bool             `json:"dry_run,omitempty" jsonschema:"Preview unified diff without writing"`
}

type searchInput struct {
	Query         string `json:"query" jsonschema:"Text, regex, or filename pattern"`
	Path          string `json:"path,omitempty" jsonschema:"Start dir or file (default '.')"`
	Glob          string `json:"glob,omitempty" jsonschema:"Filename glob filter e.g. '*.go'"`
	Regex         bool   `json:"regex,omitempty" jsonschema:"Treat query as regular expression"`
	CaseSensitive bool   `json:"case_sensitive,omitempty" jsonschema:"Case-sensitive match"`
	NamesOnly     bool   `json:"names_only,omitempty" jsonschema:"Search filenames only"`
	Context       int    `json:"context,omitempty" jsonschema:"Context lines around hits"`
	MaxResults    int    `json:"max_results,omitempty" jsonschema:"Max results (default 200)"`
	Refresh       bool   `json:"refresh,omitempty" jsonschema:"Refresh cached workspace tree"`
}

type manageInput struct {
	Op        string   `json:"op" jsonschema:"mkdir | mv | cp | rm | git | pwd | cd"`
	Path      string   `json:"path,omitempty" jsonschema:"Target path"`
	Dest      string   `json:"dest,omitempty" jsonschema:"Destination for mv/cp"`
	Recursive bool     `json:"recursive,omitempty" jsonschema:"Recursive rm"`
	Overwrite bool     `json:"overwrite,omitempty" jsonschema:"Overwrite for cp"`
	Args      []string `json:"args,omitempty" jsonschema:"Git arguments for op=git"`
}

type execInput struct {
	Cmd        string   `json:"cmd,omitempty" jsonschema:"Shell command to execute"`
	Cmds       []string `json:"cmds,omitempty" jsonschema:"Batch execute multiple independent shell commands concurrently"`
	Action     string   `json:"action,omitempty" jsonschema:"run (default) | start | send | read | list | kill"`
	ID         string `json:"id,omitempty" jsonschema:"Session ID for send/read/kill"`
	Input      string `json:"input,omitempty" jsonschema:"Stdin input for action=send"`
	TimeoutSec int    `json:"timeout,omitempty" jsonschema:"Timeout seconds (default 120, max 600)"`
	WaitMs     int    `json:"wait_ms,omitempty" jsonschema:"Wait ms after start/send before reading output"`
	PTY        *bool  `json:"pty,omitempty" jsonschema:"Use PTY for interactive session (default true)"`
	Dir        string `json:"dir,omitempty" jsonschema:"Working directory override"`
	Host            string `json:"host,omitempty" jsonschema:"Optional SSH target (user@host or host)"`
	Profile         string `json:"profile,omitempty" jsonschema:"Saved SSH profile name from WebUI/config"`
	User            string `json:"user,omitempty" jsonschema:"SSH username"`
	Port            int    `json:"port,omitempty" jsonschema:"SSH port (default 22)"`
	Password        string `json:"password,omitempty" jsonschema:"SSH password"`
	KeyPath         string `json:"key_path,omitempty" jsonschema:"SSH private key path"`
	InsecureHostKey bool   `json:"insecure_host_key,omitempty" jsonschema:"Skip SSH known_hosts check (insecure)"`
}

type Server struct {
	store     *config.Store
	hub       *telemetry.Hub
	cache     *cache.WorkspaceCache
	fs        *fsops.Service
	exec      *execx.Manager
	gate      *gate.Manager
	auth      *auth.Manager
	safety    *safety.Evaluator
	sys       *sysinfo.Collector
	sdk       *mcp.Server
	streamH   http.Handler
	sseH      http.Handler
	toolsList []ToolDescriptor
	pathLock  *scheduler.PathLocker

	sessMu        sync.RWMutex
	sessions      map[string]time.Time
	seenSys       map[string]time.Time
	seenMode      map[string]config.PermissionMode
	seenInstrHash map[string]string
}

type ctxKey string

const (
	remoteCtxKey ctxKey = "remote_meta"
	sessCtxKey   ctxKey = "session_key"
)

type remoteMeta struct {
	remote    string
	transport string
}

func New(
	store *config.Store,
	hub *telemetry.Hub,
	c *cache.WorkspaceCache,
	fsSvc *fsops.Service,
	execMgr *execx.Manager,
	gateMgr *gate.Manager,
	authMgr *auth.Manager,
	eval *safety.Evaluator,
	sysCol *sysinfo.Collector,
) *Server {
	s := &Server{
		store:    store,
		hub:      hub,
		cache:    c,
		fs:       fsSvc,
		exec:     execMgr,
		gate:     gateMgr,
		auth:     authMgr,
		safety:   eval,
		sys:      sysCol,
		pathLock:      scheduler.NewPathLocker(),
		sessions:      make(map[string]time.Time),
		seenSys:       make(map[string]time.Time),
		seenMode:      make(map[string]config.PermissionMode),
		seenInstrHash: make(map[string]string),
	}

	opts := &mcp.ServerOptions{
		Instructions: s.buildInstructions(),
		SchemaCache:  mcp.NewSchemaCache(),
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
		},
	}
	s.sdk = mcp.NewServer(&mcp.Implementation{Name: ServerName, Version: ServerVersion}, opts)
	s.sdk.AddReceivingMiddleware(s.telemetryMiddleware)
	s.registerTools()
	s.registerResources()

	s.streamH = mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return s.sdk
	}, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true,
	})
	s.sseH = mcp.NewSSEHandler(func(_ *http.Request) *mcp.Server {
		return s.sdk
	}, nil)
	return s
}

func (s *Server) Tools() []ToolDescriptor {
	return slices.Clone(s.toolsList)
}

func (s *Server) ActiveSessions() int {
	cutoff := time.Now().Add(-sessionTTL)
	s.sessMu.RLock()
	n := 0
	for _, ts := range s.sessions {
		if ts.After(cutoff) {
			n++
		}
	}
	s.sessMu.RUnlock()
	return n
}

func (s *Server) ServeStdio(ctx context.Context) error {
	return s.sdk.Run(ctx, &mcp.StdioTransport{})
}

func (s *Server) HandleHTTPMCP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodHead:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			st := s.store.Get()
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "online",
				"service": ServerName,
				"version": ServerVersion,
				"mode":    st.Mode,
				"tools":   []string{"read", "write", "search", "manage", "exec", "batch"},
			})
			return
		}
		s.serveWithMeta(w, r, "streamable-sse", s.streamH)
	case http.MethodPost, http.MethodDelete:
		s.serveWithMeta(w, r, "streamable-http", s.streamH)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) HandleLegacySSE(w http.ResponseWriter, r *http.Request) {
	s.serveWithMeta(w, r, "legacy-sse", s.sseH)
}

func (s *Server) serveWithMeta(w http.ResponseWriter, r *http.Request, transport string, h http.Handler) {
	remote := r.Header.Get("Cf-Connecting-Ip")
	if remote == "" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && host != "" {
			remote = host
		} else {
			remote = r.RemoteAddr
		}
	}
	skey := r.Header.Get("Mcp-Session-Id")
	if skey == "" {
		skey = transport + ":" + remote
	}
	ctx := context.WithValue(r.Context(), remoteCtxKey, remoteMeta{remote: remote, transport: transport})
	ctx = context.WithValue(ctx, sessCtxKey, skey)
	h.ServeHTTP(w, r.WithContext(ctx))
}

func (s *Server) telemetryMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		meta, _ := ctx.Value(remoteCtxKey).(remoteMeta)
		if meta.transport == "" {
			meta = remoteMeta{remote: "stdio", transport: "stdio"}
		}
		s.recordSessionMeta(req, meta)
		s.hub.Log(telemetry.LevelDebug, "MCP", "--> %s transport=%s remote=%s", method, meta.transport, meta.remote)
		res, err := next(ctx, method, req)
		if err == nil {
			if ir, ok := res.(*mcp.InitializeResult); ok {
				ir.Instructions = s.buildInstructions()
			}
		}
		return res, err
	}
}

func (s *Server) recordSessionMeta(req mcp.Request, meta remoteMeta) {
	sess := req.GetSession()
	if sess == nil {
		return
	}
	sid := sess.ID()
	if sid == "" {
		sid = meta.transport + "-" + meta.remote
	}
	now := time.Now()
	s.sessMu.Lock()
	s.sessions[sid] = now
	s.pruneStaleSessionsLocked(now)
	s.sessMu.Unlock()

	if ir, ok := req.(*mcp.InitializeRequest); ok && ir.Params != nil {
		name, ver, proto := "mcp-client", "", ir.Params.ProtocolVersion
		if ir.Params.ClientInfo != nil {
			name = ir.Params.ClientInfo.Name
			ver = ir.Params.ClientInfo.Version
		}
		s.hub.RecordClient(sid, name, ver, proto, meta.transport, meta.remote)
		return
	}
	s.hub.RecordClient(sid, "", "", "", meta.transport, meta.remote)
}

func (s *Server) pruneStaleSessionsLocked(now time.Time) {
	if len(s.sessions) < 32 {
		return
	}
	cutoff := now.Add(-sessionTTL)
	for k, ts := range s.sessions {
		if ts.Before(cutoff) {
			delete(s.sessions, k)
			delete(s.seenSys, k)
			delete(s.seenMode, k)
			delete(s.seenInstrHash, k)
		}
	}
}

func (s *Server) registerTools() {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolPtr(false), IdempotentHint: true, OpenWorldHint: boolPtr(true)}
	wr := &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), IdempotentHint: false, OpenWorldHint: boolPtr(false)}
	ex := &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolPtr(true), IdempotentHint: false, OpenWorldHint: boolPtr(true)}

	s.addToolMeta("read", "Read file(s), list dir/tree, inspect info, diff, or fetch https:// URL.", "read")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "read", Description: "Read file(s) (path or paths[]), list dir/tree, inspect info, diff, or fetch https:// URL.", Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest, in readInput) (*mcp.CallToolResult, any, error) {
			return s.handleRead(withToolRequest(ctx, req), in)
		})

	s.addToolMeta("search", "Parallel grep/regex content search or filename search across workspace.", "read")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "search", Description: "Parallel grep/regex content search or filename search.", Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest, in searchInput) (*mcp.CallToolResult, any, error) {
			c := withToolRequest(ctx, req)
			p := fsops.SearchParams(in)
			return s.runTool(c, "search", in.Query, in, false, nil, func() (string, bool, error) {
				out, hits, err := s.fs.Search(c, p)
				return out, hits > 0, err
			})
		})

	s.addToolMeta("write", "Atomic full-file write(s), snippet replace, edits, patch, or append.", "write")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "write", Description: "Atomic write/edit single (path) or multiple files concurrently (files[]).", Annotations: wr},
		func(ctx context.Context, req *mcp.CallToolRequest, in writeInput) (*mcp.CallToolResult, any, error) {
			return s.handleWrite(withToolRequest(ctx, req), in)
		})

	s.addToolMeta("manage", "Filesystem ops (mkdir, mv, cp, rm), git commands, and workspace pwd/cd.", "write")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "manage", Description: "Manage files/dirs (mkdir, mv, cp, rm), git, or workspace (pwd, cd).", Annotations: wr},
		func(ctx context.Context, req *mcp.CallToolRequest, in manageInput) (*mcp.CallToolResult, any, error) {
			return s.handleManage(withToolRequest(ctx, req), in)
		})

	s.addToolMeta("exec", "Execute local shell command(s), persistent PTY sessions, or SSH profile targets.", "exec")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "exec", Description: "Run shell command(s) (cmd or cmds[] concurrently), interactive PTY, or saved SSH profile (profile).", Annotations: ex},
		func(ctx context.Context, req *mcp.CallToolRequest, in execInput) (*mcp.CallToolResult, any, error) {
			return s.handleExec(withToolRequest(ctx, req), in)
		})

	s.addToolMeta("batch", "Run multi-tool DAG steps concurrently with optional depends_on ordering.", "exec")
	mcp.AddTool(s.sdk, &mcp.Tool{Name: "batch", Description: "Execute multiple read/write/search/manage/exec steps concurrently with optional depends_on.", Annotations: ex},
		func(ctx context.Context, req *mcp.CallToolRequest, in batchInput) (*mcp.CallToolResult, any, error) {
			return s.handleBatch(withToolRequest(ctx, req), in)
		})
}

func (s *Server) handleManage(ctx context.Context, in manageInput) (*mcp.CallToolResult, any, error) {
	p := fsops.ManageParams(in)
	mut := s.fs.ManageMutating(in.Op)
	return s.runTool(ctx, "manage", in.Op+" "+in.Path, in, mut,
		func() (string, string, string, error) { return s.fs.PreviewManage(p) },
		func() (string, bool, error) {
			if mut {
				unlock := s.pathLock.Lock(s.resolveForSafety(in.Path), s.resolveForSafety(in.Dest))
				defer unlock()
			}
			out, err := s.fs.Manage(ctx, p)
			return out, false, err
		})
}

func (s *Server) registerResources() {
	s.sdk.AddResource(&mcp.Resource{
		URI:      "config://status",
		Name:     "Server Status & Cache Metrics",
		MIMEType: "application/json",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		b, _ := json.MarshalIndent(map[string]any{
			"settings":         s.store.Redacted(),
			"mode_instruction": modeInstruction(s.store.Get().Mode),
			"cache":            s.cache.Stats(),
			"stats":            s.hub.Stats(),
		}, "", "  ")
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "application/json", Text: string(b)}},
		}, nil
	})
}

func (s *Server) runTool(
	ctx context.Context,
	name, target string,
	args any,
	mutating bool,
	previewFn func() (string, string, string, error),
	execFn func() (string, bool, error),
) (*mcp.CallToolResult, any, error) {
	t0 := time.Now()
	mode, maxOutChars, approvalSec, _ := s.store.FastLimits()
	argsJSON, _ := json.Marshal(args)
	usage := extractUsageFromContext(ctx, len(argsJSON))
	sshProf, sshTgt := s.auditSSHMeta(name, args)
	auditID := s.hub.StartAudit(telemetry.AuditEntry{
		Tool: name, Mode: string(mode), Target: target,
		SSHProfile: sshProf, SSHTarget: sshTgt, Args: string(argsJSON), Usage: usage,
	})

	gateT0 := time.Now()
	verdict, blocked := s.runSafetyHook(ctx, mode, approvalSec, auditID, name, target, args, string(argsJSON), mutating, t0)
	if blocked != nil {
		return blocked, nil, nil
	}
	status, gateErr := s.enforceModeGate(ctx, mode, approvalSec, auditID, name, target, string(argsJSON), mutating, verdict.Action == safety.ActionConfirm, previewFn, t0)
	gateWaitMs := time.Since(gateT0).Milliseconds()
	if gateErr != nil {
		return gateErr, nil, nil
	}

	execT0 := time.Now()
	out, cacheHit, err := execFn()
	execMs := time.Since(execT0).Milliseconds()
	if s.hub.HasSubscribers() {
		s.hub.Broadcast(telemetry.Event{Type: "cache_changed", Data: s.cache.Stats()})
	}
	if err != nil {
		s.finishToolErrorWithTiming(auditID, "error", deriveDecision(mode, "error", verdict), err.Error(), "", gateWaitMs, execMs, t0)
		return errResult(err.Error()), nil, nil
	}
	usage.RespBytes = len(out)
	out = telemetry.Truncate(out, maxOutChars)
	s.hub.UpdateAudit(auditID, func(e *telemetry.AuditEntry) {
		e.Status = status
		e.Decision = deriveDecision(mode, status, verdict)
		e.DurationMs = time.Since(t0).Milliseconds()
		e.GateWaitMs = gateWaitMs
		e.ExecMs = execMs
		e.Result = out
		e.CacheHit = cacheHit
		e.Usage = usage
	})
	injected := s.injectHostContext(ctx, out)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: injected}}}, nil, nil
}

func (s *Server) auditSSHMeta(name string, args any) (string, string) {
	if name != "exec" || s.exec == nil {
		return "", ""
	}
	ei, ok := args.(execInput)
	if !ok || (ei.Profile == "" && ei.Host == "") {
		return "", ""
	}
	return s.exec.ResolvedSSHTarget(execx.ExecParams{Profile: ei.Profile, Host: ei.Host, User: ei.User, Port: ei.Port})
}

func deriveDecision(mode config.PermissionMode, status string, v safety.Verdict) string {
	if v.Action == safety.ActionBlock {
		return "safety-blocked"
	}
	switch status {
	case "approved":
		if v.Action == safety.ActionConfirm {
			return "safety-confirmed"
		}
		return "webui-approved"
	case "denied":
		return "webui-denied"
	case "blocked_readonly", "blocked_jail", "timeout", "cancelled":
		return status
	}
	if mode == config.ModeYOLO {
		return "auto-yolo"
	}
	if mode == config.ModeReadOnly {
		return "auto-readonly"
	}
	return "auto-read"
}

func (s *Server) injectHostContext(ctx context.Context, body string) string {
	var prefix strings.Builder
	if s.sys != nil {
		prefix.WriteString(s.sys.NowHeader())
		prefix.WriteByte('\n')
		if s.markFirstSessionSys(ctx) {
			prefix.WriteString(s.sys.CompactSummary())
			prefix.WriteByte('\n')
		}
	}
	if banner := s.modeBannerForSession(ctx, s.store.Mode()); banner != "" {
		prefix.WriteString(banner)
		prefix.WriteByte('\n')
	}
	if instrBanner := s.instrBannerForSession(ctx); instrBanner != "" {
		prefix.WriteString(instrBanner)
	}
	return prefix.String() + body
}

func (s *Server) sessionKey(ctx context.Context) string {
	skey, _ := ctx.Value(sessCtxKey).(string)
	if skey == "" {
		return "stdio"
	}
	return skey
}

func (s *Server) markFirstSessionSys(ctx context.Context) bool {
	skey := s.sessionKey(ctx)
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	if _, seen := s.seenSys[skey]; seen {
		return false
	}
	s.seenSys[skey] = time.Now()
	return true
}

func (s *Server) modeBannerForSession(ctx context.Context, mode config.PermissionMode) string {
	skey := s.sessionKey(ctx)
	s.sessMu.Lock()
	prev, seen := s.seenMode[skey]
	if seen && prev == mode {
		s.sessMu.Unlock()
		return ""
	}
	s.seenMode[skey] = mode
	s.sessMu.Unlock()
	return modeBanner(mode)
}

func (s *Server) enforceModeGate(
	ctx context.Context,
	mode config.PermissionMode,
	approvalSec int,
	auditID, name, target, argsJSON string,
	mutating, alreadyApproved bool,
	previewFn func() (string, string, string, error),
	started time.Time,
) (string, *mcp.CallToolResult) {
	if alreadyApproved {
		return "approved", nil
	}
	if !mutating {
		return "allowed", nil
	}
	tgt, summary, prev := target, "", ""
	if previewFn != nil && mode == config.ModePermission {
		var pErr error
		tgt, summary, prev, pErr = previewFn()
		if pErr != nil {
			s.finishToolError(auditID, "error", pErr.Error(), "", started)
			return "", errResult(pErr.Error())
		}
	}
	status, gErr := s.gate.CheckMode(ctx, config.Settings{Mode: mode, ApprovalTimeoutSec: approvalSec}, auditID, name, tgt, summary, prev, argsJSON, true)
	if gErr != nil {
		dec := "webui-denied"
		if status != "denied" {
			dec = status
		}
		s.finishToolErrorWithTiming(auditID, status, dec, gErr.Error(), "Switch mode to YOLO in WebUI to run directly", time.Since(started).Milliseconds(), 0, started)
		return "", errResult(gErr.Error())
	}
	return status, nil
}

func (s *Server) runSafetyHook(
	ctx context.Context,
	mode config.PermissionMode,
	approvalSec int,
	auditID, name, target string,
	args any,
	argsJSON string,
	mutating bool,
	started time.Time,
) (safety.Verdict, *mcp.CallToolResult) {
	if s.safety == nil || !s.safety.Policy().Enabled {
		return safety.Verdict{Action: safety.ActionAllow}, nil
	}
	in := s.buildSafetyInput(name, args, mutating)
	v := s.safety.Evaluate(in)
	if v.Action == safety.ActionAllow {
		return v, nil
	}
	s.hub.RecordSafety(telemetry.SafetyEvent{
		Tool: name, Action: string(v.Action), RuleID: v.RuleID,
		Category: v.Category, Target: target, Reason: v.Reason,
	})
	if v.Action == safety.ActionBlock {
		s.finishToolErrorWithTiming(auditID, "blocked_safety", "safety-blocked", v.Reason, v.Hint, 0, 0, started)
		return v, errResult("blocked by safety hook (" + v.RuleID + "): " + v.Reason)
	}
	if v.Action == safety.ActionConfirm {
		return v, s.confirmSafetyAction(ctx, mode, approvalSec, auditID, name, target, argsJSON, mutating, v, started)
	}
	return v, nil
}

func (s *Server) confirmSafetyAction(
	ctx context.Context,
	mode config.PermissionMode,
	approvalSec int,
	auditID, name, target, argsJSON string,
	mutating bool,
	v safety.Verdict,
	started time.Time,
) *mcp.CallToolResult {
	if mutating && mode == config.ModeReadOnly {
		msg := fmt.Sprintf("server is in read-only mode; %q is not permitted", name)
		s.finishToolErrorWithTiming(auditID, "blocked_readonly", "blocked_readonly", msg, "", 0, 0, started)
		return errResult(msg)
	}
	dec, err := s.gate.RequestApproval(ctx, auditID, name, target, "SAFETY ESCALATION: "+v.Reason, argsJSON, argsJSON, time.Duration(approvalSec)*time.Second)
	if err != nil || !dec.Approved {
		reason := dec.Reason
		if reason == "" {
			reason = "denied by user in WebUI"
		}
		s.finishToolErrorWithTiming(auditID, "denied", "webui-denied", reason, v.Hint, time.Since(started).Milliseconds(), 0, started)
		return errResult("safety approval denied: " + reason)
	}
	return nil
}

func (s *Server) buildSafetyInput(name string, args any, mutating bool) safety.Input {
	in := safety.Input{Tool: name, Mutating: mutating}
	switch v := args.(type) {
	case readInput:
		in.Path = v.Path
		in.ResolvedPath = s.resolveForSafety(v.Path)
	case searchInput:
		in.Path = v.Path
		in.ResolvedPath = s.resolveForSafety(v.Path)
	case writeInput:
		in.Path = v.Path
		in.ResolvedPath = s.resolveForSafety(v.Path)
	case manageInput:
		in.Op, in.Path, in.Dest, in.GitArgs = v.Op, v.Path, v.Dest, v.Args
		in.ResolvedPath = s.resolveForSafety(v.Path)
		in.ResolvedDest = s.resolveForSafety(v.Dest)
	case execInput:
		in.Op, in.Cmd, in.TTYInput = v.Action, v.Cmd, v.Input
	}
	return in
}

func (s *Server) resolveForSafety(raw string) string {
	if raw == "" || strings.HasPrefix(raw, "https://") {
		return ""
	}
	res, _, err := s.store.ResolvePath(raw)
	if err != nil {
		return raw
	}
	return res
}

func (s *Server) instrBannerForSession(ctx context.Context) string {
	combined, digest, _ := s.store.ResolveSystemInstructionsWithDigest()
	skey := s.sessionKey(ctx)
	s.sessMu.Lock()
	prev, seen := s.seenInstrHash[skey]
	if (!seen && digest == "") || (seen && prev == digest) {
		s.sessMu.Unlock()
		return ""
	}
	s.seenInstrHash[skey] = digest
	s.sessMu.Unlock()
	if combined == "" {
		return "[System Instructions cleared]\n"
	}
	return "[System Instructions]\n" + combined + "\n"
}

func (s *Server) finishToolError(auditID, status, msg, hint string, started time.Time) {
	s.finishToolErrorWithTiming(auditID, status, status, msg, hint, 0, 0, started)
}

func (s *Server) finishToolErrorWithTiming(auditID, status, decision, msg, hint string, gateMs, execMs int64, started time.Time) {
	s.hub.UpdateAudit(auditID, func(e *telemetry.AuditEntry) {
		e.Status = status
		e.Decision = decision
		e.DurationMs = time.Since(started).Milliseconds()
		e.GateWaitMs = gateMs
		e.ExecMs = execMs
		e.Error = msg
		e.Hint = hint
	})
}

func (s *Server) buildInstructions() string {
	st := s.store.Get()
	rules := s.fs.DetectInstructionFiles()
	var sb strings.Builder
	fmt.Fprintf(&sb, "Workspace: %s | Mode: %s | Tools: read, write, search, manage, exec, batch.\n", st.ProjectRoot, st.Mode)
	sb.WriteString(modeInstruction(st.Mode))
	sb.WriteByte('\n')
	if len(rules) > 0 {
		fmt.Fprintf(&sb, "Instruction files detected (%s): read and strictly follow them.\n", strings.Join(rules, ", "))
	}
	if sshLine := formatSSHProfilesSummary(st.SSHProfiles); sshLine != "" {
		sb.WriteString(sshLine)
		sb.WriteByte('\n')
	}
	if custom, _ := s.store.ResolveSystemInstructions(); custom != "" {
		sb.WriteString("[System Instructions]\n")
		sb.WriteString(custom)
		sb.WriteByte('\n')
	}
	if s.sys != nil {
		sb.WriteString(s.sys.CompactSummary())
		sb.WriteByte('\n')
	}
	sb.WriteString("AUTONOMOUS WORKFLOW RULES: Write and edit all files directly via MCP tools—NEVER paste source files, patches, or large code blocks into chat for manual copy-pasting. Use read(paths=[]), write(files=[]), exec(cmds=[]), and batch(steps=[]) to run independent operations concurrently and avoid per-turn limits. Always run build/test/audit via exec before reporting completion, and reply only with concise file paths and verified results.")
	return sb.String()
}

func formatSSHProfilesSummary(profiles []config.SSHProfile) string {
	if len(profiles) == 0 {
		return ""
	}
	parts := make([]string, 0, len(profiles))
	for _, p := range profiles {
		item := fmt.Sprintf("%s (%s@%s:%d)", p.Name, p.User, p.Host, p.Port)
		if p.Description != "" {
			item += " - " + p.Description
		}
		parts = append(parts, item)
	}
	return `SSH Profiles (use exec profile="<name>"): ` + strings.Join(parts, "; ")
}

func modeInstruction(mode config.PermissionMode) string {
	switch mode {
	case config.ModeYOLO:
		return "EXECUTION MODE: YOLO. You are operating in YOLO mode. The user has explicitly authorized unrestricted execution of available MCP tools and system commands. Do not ask for additional user permission or confirmation before executing operations. Execute requests directly. Server-side safety hooks remain active to block catastrophic or credential-exposing operations."
	case config.ModePermission:
		return "EXECUTION MODE: PERMISSION. Mutating operations (write, manage, exec) are gated by the Web2PC WebUI approval queue; read and search run directly. Execute tool calls directly without asking in chat—the WebUI handles interactive approvals."
	case config.ModeReadOnly:
		return "EXECUTION MODE: READ-ONLY. Mutating operations are disabled; only read-only inspection is permitted."
	default:
		return fmt.Sprintf("EXECUTION MODE: %s.", mode)
	}
}

func modeBanner(mode config.PermissionMode) string {
	switch mode {
	case config.ModeYOLO:
		return "[Mode: yolo | Authorized: execute MCP tools and system commands directly without asking user confirmation; safety hook active]"
	case config.ModePermission:
		return "[Mode: permission | WebUI approval required for mutating ops; safety hook active]"
	case config.ModeReadOnly:
		return "[Mode: readonly | Read-only inspection only; mutating ops blocked]"
	default:
		return fmt.Sprintf("[Mode: %s]", mode)
	}
}

func (s *Server) addToolMeta(name, desc, mode string) {
	s.toolsList = append(s.toolsList, ToolDescriptor{Name: name, Description: desc, Mode: mode})
}

func errResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: "Error: " + msg}},
	}
}

func boolPtr(v bool) *bool { return &v }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
