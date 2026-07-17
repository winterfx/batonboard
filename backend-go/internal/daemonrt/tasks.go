package daemonrt

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/winterfx/batonboard/backend-go/internal/capabilities"
	"github.com/winterfx/batonboard/backend-go/internal/connstore"
	"github.com/winterfx/batonboard/backend-go/internal/taskspace"
	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// defaultTaskTimeout bounds a single task run. Task runs have no turn cap
// (claude is spawned without --max-turns), so without a wall-clock budget a
// stuck agent — looping on a failing command — would run until manually
// cancelled, burning tokens and holding a concurrency slot. Override with
// OPEN_TICKETS_TASK_TIMEOUT (a Go duration, e.g. "90m"); an empty, unparseable,
// or non-positive value falls back to this default.
const defaultTaskTimeout = 45 * time.Minute

func taskTimeoutFromEnv() time.Duration {
	if v := strings.TrimSpace(os.Getenv("OPEN_TICKETS_TASK_TIMEOUT")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		slog.Warn("ignoring invalid OPEN_TICKETS_TASK_TIMEOUT; using default", "value", v, "default", defaultTaskTimeout)
	}
	return defaultTaskTimeout
}

// taskRunner tracks in-flight tasks so cancel_task can stop the
// corresponding subprocess. It is concurrency-safe and meant to be
// used once per daemon WS session.
type taskRunner struct {
	registry *agentkind.Registry
	caps     *capabilities.Service
	// connectors is the daemon-local personal credential store; spawn env
	// injection reads it directly (values never ride dispatch frames).
	connectors *connstore.Store
	timeout    time.Duration
	// teamAddr is the daemon's team MCP endpoint ("127.0.0.1:<port>"), or ""
	// if it failed to start (team tools disabled). Only chat turns
	// (RunConversationTurn) inject it; task runs never do.
	teamAddr string

	mu      sync.Mutex
	running map[string]context.CancelFunc
	// turnConv maps a conversation turn's key → its conversation id, so
	// CancelConversation can stop every in-flight turn of a conversation
	// (a parallel stage may have several running at once). turnAgent maps the
	// same key → the turn's agent id, for agent-scoped cancels.
	turnConv  map[string]string
	turnAgent map[string]string
}

func newTaskRunner(registry *agentkind.Registry, caps *capabilities.Service, teamAddr string, connectors *connstore.Store) *taskRunner {
	if connectors == nil {
		connectors = connstore.New("") // empty store; Set fails, reads are empty
	}
	return &taskRunner{
		registry:   registry,
		caps:       caps,
		connectors: connectors,
		timeout:    taskTimeoutFromEnv(),
		teamAddr:   teamAddr,
		running:    map[string]context.CancelFunc{},
		turnConv:   map[string]string{},
		turnAgent:  map[string]string{},
	}
}

// codexPluginGates ensures the agent's capabilities are installed in the
// codex pocket and returns the full per-spawn gate table (capabilities
// true, every other installed plugin explicit false). nil when the agent
// declares no capabilities AND nothing is installed (no management needed).
func (t *taskRunner) codexPluginGates(ctx context.Context, declared, marketplaceURLs []string, logKey, logVal string) map[string]bool {
	if t.caps == nil {
		return nil
	}
	installed, errs := t.caps.EnsureCodexPlugins(ctx, declared, marketplaceURLs)
	if len(errs) > 0 {
		slog.Warn("codex capability install had errors", logKey, logVal, "errors", errs)
	}
	if len(installed) == 0 {
		return nil
	}
	want := make(map[string]bool, len(declared))
	for _, k := range declared {
		want[strings.TrimSpace(k)] = true
	}
	gates := make(map[string]bool, len(installed))
	for _, k := range installed {
		gates[k] = want[k]
	}
	return gates
}

// connectorEnvFor narrows the local connector store to the env names the
// run's plugins declare or reference (requires contract + .mcp.json scan —
// see capabilities.EnvWhitelist). pluginDirs, when already resolved (claude
// path), are used directly; otherwise (codex path) the same capability keys
// resolve against the claude-ledger install paths. nil when nothing survives,
// so a credential no dispatched plugin declares never enters an agent
// process.
func (t *taskRunner) connectorEnvFor(pluginDirs, capKeys []string) map[string]string {
	values := t.connectors.Values()
	if len(values) == 0 {
		return nil
	}
	dirs := pluginDirs
	if len(dirs) == 0 && t.caps != nil {
		dirs = t.caps.InstallPathsFor(capKeys)
	}
	return capabilities.FilterEnv(values, capabilities.EnvWhitelist(dirs))
}

// Run dispatches a run_task. The daemon owns the workspace: it derives a
// deterministic per-task directory from the task id, writes req.AgentDescription
// into its CLAUDE.md, installs req.Capabilities project-scope, then spawns
// the appropriate agent CLI there. The agent is a pure manifest — there is no
// agent base dir to clone from. The absolute workspace path is reported back
// via a status task_event so the server can persist it. Prepare is idempotent,
// so chat/retry reuse the same directory.
func (t *taskRunner) Run(parent context.Context, conn *websocket.Conn, req protocol.RunTask) {
	kind := protocol.NormalizeHarness(req.Harness)
	backend, err := t.registry.Lookup(kind)
	if err != nil {
		writeTaskEvent(parent, conn, protocol.TaskEvent{
			TaskID:  req.TaskID,
			Kind:    protocol.TaskEventError,
			Content: err.Error(),
		})
		writeTaskEvent(parent, conn, protocol.TaskEvent{
			TaskID: req.TaskID,
			Kind:   protocol.TaskEventDone,
			Status: "failed",
		})
		return
	}

	// Build the per-task workspace from the manifest: mkdir the deterministic
	// per-task dir, then write the agent role into its CLAUDE.md (best-effort).
	// On a hard prepare failure, fail the task rather than run claude in the
	// wrong place.
	failTask := func(msg string) {
		writeTaskEvent(parent, conn, protocol.TaskEvent{TaskID: req.TaskID, Kind: protocol.TaskEventError, Content: msg})
		writeTaskEvent(parent, conn, protocol.TaskEvent{TaskID: req.TaskID, Kind: protocol.TaskEventDone, Status: "failed"})
	}
	runDir := taskspace.ComputePath(req.TaskID)
	if err := taskspace.Prepare(runDir, req.TaskID); err != nil {
		slog.Warn("task workspace prepare failed", "task", req.TaskID, "task_dir", runDir, "err", err)
		failTask("task workspace prepare failed: " + err.Error())
		return
	}
	if err := taskspace.WriteRole(runDir, req.AgentDescription); err != nil {
		slog.Warn("write agent role failed", "task", req.TaskID, "task_dir", runDir, "err", err)
	}

	// Materialize user-uploaded attachments before the CLI starts, and tell the
	// agent where they landed. A write failure fails the task — running without
	// a file the user explicitly attached silently degrades the run.
	prompt := req.Prompt
	trailer, aErr := materializeAttachments(runDir, req.Attachments)
	if aErr != nil {
		slog.Warn("write attachments failed", "task", req.TaskID, "task_dir", runDir, "err", aErr)
		failTask("write attachments failed: " + aErr.Error())
		return
	}
	prompt += trailer

	// Report the workspace path back so the server can persist it (UI
	// deep-links, cleanup hint).
	if meta, mErr := json.Marshal(map[string]string{"workspace_path": runDir}); mErr == nil {
		writeTaskEvent(parent, conn, protocol.TaskEvent{
			TaskID: req.TaskID, Kind: protocol.TaskEventStatus, Meta: meta,
		})
	}

	// Resolve the agent's plugins. For claude: --plugin-dir paths (pocket
	// cache, session-only, no workspace writes). For codex: ensure-install +
	// per-spawn gate table (managed [plugins] block). Best-effort in both cases:
	// a plugin that can't resolve is skipped so the run still starts.
	var pluginDirs []string
	var pluginGates map[string]bool
	switch kind {
	case protocol.HarnessCodex:
		pluginGates = t.codexPluginGates(parent, req.Capabilities, req.CapabilityMarketplaceURLs, "task", req.TaskID)
	default: // claude
		if t.caps != nil && len(req.Capabilities) > 0 {
			dirs, errs := t.caps.ResolvePluginDirs(parent, req.Capabilities, req.CapabilityMarketplaceURLs)
			pluginDirs = dirs
			if len(errs) > 0 {
				slog.Warn("per-task capability resolve had errors",
					"task", req.TaskID, "task_dir", runDir,
					"resolved", dirs, "errors", errs)
			}
		}
	}

	// Bound the run with a wall-clock budget. cancel_task still works (it calls
	// this cancel func); the deadline is the automatic backstop. On expiry the
	// ctx flips to DeadlineExceeded, exec kills claude, and the backend reports
	// the run as timed out.
	ctx, cancel := context.WithTimeout(parent, t.timeout)
	t.mu.Lock()
	if existing, ok := t.running[req.TaskID]; ok {
		// Same task fired twice. Cancel the old one to avoid two
		// processes against the same working dir.
		existing()
	}
	t.running[req.TaskID] = cancel
	t.mu.Unlock()

	go func() {
		defer func() {
			t.mu.Lock()
			delete(t.running, req.TaskID)
			t.mu.Unlock()
			cancel()
		}()
		emit := func(ev protocol.TaskEvent) {
			writeTaskEvent(parent, conn, ev)
		}
		if err := backend.Execute(ctx, agentkind.Run{
			TaskID:          req.TaskID,
			AgentKind:       kind,
			WorkingDir:      runDir,
			Prompt:          prompt,
			ResumeSessionID: req.ResumeSessionID,
			Sandbox:         req.Sandbox,
			Model:           req.Model,
			PluginDirs:      pluginDirs,
			PluginGates:     pluginGates,
			ExtraEnv:        t.connectorEnvFor(pluginDirs, req.Capabilities),
		}, emit); err != nil {
			slog.Info("agent execute returned", "task", req.TaskID, "err", err)
		}
	}()
}

// materializeAttachments writes user-uploaded attachments into dir and returns
// the prompt trailer pointing the agent at them ("" when there are none).
func materializeAttachments(dir string, attachments []protocol.Attachment) (string, error) {
	if len(attachments) == 0 {
		return "", nil
	}
	atts := make([]taskspace.Attachment, 0, len(attachments))
	for _, a := range attachments {
		atts = append(atts, taskspace.Attachment{Name: a.Name, Data: a.Data})
	}
	rels, err := taskspace.WriteAttachments(dir, atts)
	if err != nil {
		return "", err
	}
	return "\n\nThe user attached these files (saved in this workspace):\n- " +
		strings.Join(rels, "\n- "), nil
}

// RunChat dispatches a chat_message just like Run but carries
// ResumeSessionID so the backend can continue a prior conversation.
func (t *taskRunner) RunChat(parent context.Context, conn *websocket.Conn, req protocol.ChatMessage) {
	t.Run(parent, conn, protocol.RunTask{
		TaskID:                    req.TaskID,
		AgentID:                   req.AgentID,
		Capabilities:              req.Capabilities,
		CapabilityMarketplaceURLs: req.CapabilityMarketplaceURLs,
		AgentDescription:          req.AgentDescription,
		Prompt:                    req.Content,
		ResumeSessionID:           req.ResumeSessionID,
		Sandbox:                   req.Sandbox,
		Model:                     req.Model,
		Harness:                   req.Harness,
		Attachments:               req.Attachments,
	})
}

// emptySettingSources is the --setting-sources value chat runs use: load no
// on-disk settings at all (see agentkind.Run.SettingSources). Taken by address.
var emptySettingSources = ""

// convRunKey namespaces a conversation's entry in the running map so it can't
// collide with a task id.
func convRunKey(conversationID string) string { return "conv:" + conversationID }

// RunConversationTurn dispatches one chat-mode agent turn. Unlike Run it does
// NOT own a per-task workspace: it runs claude in the conversation's shared
// WorkspacePath with no taskspace prepare, no CLAUDE.md write, and no
// project-scope plugin install. The agent's plugins are injected session-only
// via PluginDirs (--plugin-dir) and its role via --append-system-prompt, so
// several agents share one workspace without their plugin sets colliding and
// the workspace's own .claude is never written. Emitted events are stamped
// with ConversationID/MessageID so the server routes them to the conversation
// instead of a task.
func (t *taskRunner) RunConversationTurn(parent context.Context, conn *websocket.Conn, req protocol.RunConversationTurn) {
	emit := func(ev protocol.TaskEvent) {
		ev.TaskID = ""
		ev.ConversationID = req.ConversationID
		ev.MessageID = req.MessageID
		ev.TurnID = req.TurnID
		ev.AgentID = req.AgentID // "" for the raw/default agent
		writeTaskEvent(parent, conn, ev)
	}
	failTurn := func(msg string) {
		emit(protocol.TaskEvent{Kind: protocol.TaskEventError, Content: msg})
		emit(protocol.TaskEvent{Kind: protocol.TaskEventDone, Status: "failed"})
	}
	if req.WorkspacePath == "" {
		failTurn("conversation has no workspace_path")
		return
	}
	// Write user-uploaded attachments into the shared workspace (only the
	// batch's first turn carries them) and point the agent at the files.
	prompt := req.Prompt
	trailer, aErr := materializeAttachments(req.WorkspacePath, req.Attachments)
	if aErr != nil {
		slog.Warn("write attachments failed", "conversation", req.ConversationID, "workspace", req.WorkspacePath, "err", aErr)
		failTurn("write attachments failed: " + aErr.Error())
		return
	}
	prompt += trailer
	convKind := protocol.NormalizeHarness(req.Harness)
	backend, err := t.registry.Lookup(convKind)
	if err != nil {
		failTurn(err.Error())
		return
	}

	// Resolve the agent's plugins. For claude: --plugin-dir paths (pocket
	// cache, session-only, no workspace writes). For codex: ensure-install +
	// per-spawn gate table (managed [plugins] block). Best-effort in both cases:
	// a plugin that can't resolve is skipped so the turn still runs.
	var pluginDirs []string
	var pluginGates map[string]bool
	switch convKind {
	case protocol.HarnessCodex:
		pluginGates = t.codexPluginGates(parent, req.Capabilities, req.CapabilityMarketplaceURLs, "conversation", req.ConversationID)
	default: // claude
		if t.caps != nil && len(req.Capabilities) > 0 {
			dirs, errs := t.caps.ResolvePluginDirs(parent, req.Capabilities, req.CapabilityMarketplaceURLs)
			pluginDirs = dirs
			if len(errs) > 0 {
				slog.Warn("conversation plugin resolve had errors",
					"conversation", req.ConversationID, "resolved", dirs, "errors", errs)
			}
		}
	}

	ctx, cancel := context.WithTimeout(parent, t.timeout)
	// Key by TurnID so concurrent turns of ONE conversation (a parallel stage)
	// coexist instead of cancelling each other. Fall back to the conversation
	// key for older servers that don't send a TurnID (serial-only behaviour).
	key := req.TurnID
	if key == "" {
		key = convRunKey(req.ConversationID)
	}
	t.mu.Lock()
	if existing, ok := t.running[key]; ok {
		existing() // same turn re-fired (retry): cancel the stale one
	}
	t.running[key] = cancel
	t.turnConv[key] = req.ConversationID
	t.turnAgent[key] = req.AgentID
	t.mu.Unlock()

	go func() {
		defer func() {
			t.mu.Lock()
			delete(t.running, key)
			delete(t.turnConv, key)
			delete(t.turnAgent, key)
			t.mu.Unlock()
			cancel()
		}()
		if err := backend.Execute(ctx, agentkind.Run{
			TaskID:             req.MessageID, // correlation/logging only
			AgentKind:          convKind,
			WorkingDir:         req.WorkspacePath,
			Prompt:             prompt,
			ResumeSessionID:    req.ResumeSessionID,
			Sandbox:            req.Sandbox,
			PluginDirs:         pluginDirs,
			PluginGates:        pluginGates,
			ExtraEnv:           t.connectorEnvFor(pluginDirs, req.Capabilities),
			SystemPromptAppend: req.AgentDescription,
			SettingSources:     &emptySettingSources,
			Model:              req.Model,
			TeamMCP: func() *agentkind.TeamMCP {
				if req.TurnToken == "" || t.teamAddr == "" {
					return nil
				}
				return &agentkind.TeamMCP{Addr: t.teamAddr, Token: req.TurnToken}
			}(),
		}, emit); err != nil {
			slog.Info("conversation turn execute returned", "conversation", req.ConversationID, "err", err)
		}
	}()
}

// CancelConversation stops in-flight turns of a conversation (a parallel stage
// may have several). agentID "" = every turn; set = only that agent's turns
// (an agent-scoped stop — other agents' turns keep running). Returns true if
// any were running.
func (t *taskRunner) CancelConversation(conversationID, agentID string) bool {
	t.mu.Lock()
	var cancels []context.CancelFunc
	for key, conv := range t.turnConv {
		if conv != conversationID {
			continue
		}
		if agentID != "" && t.turnAgent[key] != agentID {
			continue
		}
		if c, ok := t.running[key]; ok {
			cancels = append(cancels, c)
		}
	}
	t.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	return len(cancels) > 0
}

// CleanupWorkspace tears down a per-task workspace. Called when the
// server archives or deletes the task. Best-effort: errors are logged,
// not returned.
//
// It first uninstalls the per-task project-scope plugins (cwd=workspace,
// while the dir still exists) so installed_plugins.json doesn't accumulate
// dead projectPath rows, then rm -rf's the directory — symmetric with the
// install Run does on first prepare.
func (t *taskRunner) CleanupWorkspace(req protocol.CleanupTaskWorkspace) {
	if req.TaskID == "" {
		return
	}
	// The daemon owns the path: derive it from the task id — that derivation
	// is authoritative. The server also sends the DB-persisted path, but that
	// value round-trips through a daemon status event and the server DB, so
	// it is only trusted when it still points inside the daemon-owned tasks
	// root. Anything else (legacy rows from when agents had a working_dir, a
	// corrupted event, a manual DB edit) is refused — this is an rm -rf.
	taskDir := taskspace.ComputePath(req.TaskID)
	if hint := req.TaskWorkspacePath; hint != "" && hint != taskDir {
		// IsUnder(parent, parent) is true, so explicitly refuse the tasks root
		// itself — RemoveAll on it would wipe every task's workspace.
		tasksRoot := filepath.Dir(taskDir)
		if hint != tasksRoot && taskspace.IsUnder(tasksRoot, hint) {
			taskDir = hint
		} else {
			slog.Warn("task workspace cleanup: ignoring hint outside tasks root",
				"task", req.TaskID, "hint", hint, "derived", taskDir)
		}
	}
	if t.caps != nil {
		r := t.caps.UninstallProjectPlugins(context.Background(), taskDir)
		if len(r.Errors) > 0 {
			slog.Warn("per-task project-plugin uninstall had errors",
				"task", req.TaskID, "task_dir", taskDir,
				"removed", r.Removed, "errors", r.Errors)
		} else if len(r.Removed) > 0 {
			slog.Info("uninstalled per-task project plugins",
				"task", req.TaskID, "task_dir", taskDir, "removed", r.Removed)
		}
	}
	if err := taskspace.Cleanup(taskDir, req.TaskID); err != nil {
		slog.Warn("task workspace cleanup failed",
			"task", req.TaskID, "task_dir", taskDir, "err", err)
	}
}

// Cancel stops a running task. Returns false if there's no such task.
func (t *taskRunner) Cancel(taskID string) bool {
	t.mu.Lock()
	cancel, ok := t.running[taskID]
	delete(t.running, taskID)
	t.mu.Unlock()
	if !ok {
		return false
	}
	cancel()
	return true
}

func writeTaskEvent(ctx context.Context, conn *websocket.Conn, ev protocol.TaskEvent) {
	msg, err := protocol.Encode(protocol.TypeTaskEvent, ev)
	if err != nil {
		slog.Warn("encode task_event", "err", err)
		return
	}
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := conn.Write(wctx, websocket.MessageText, msg); err != nil {
		slog.Warn("write task_event", "err", err)
	}
}
