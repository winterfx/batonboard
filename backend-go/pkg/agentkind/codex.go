package agentkind

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// CodexBackend drives OpenAI's `codex app-server` over stdio using
// line-delimited JSON-RPC 2.0. It is the multi-harness sibling of
// ClaudeBackend and honours the same Backend contract: emit exactly one `done`
// before returning, and return ctx.Err() on cancellation.
//
// Only the modern app-server "raw v2" notification protocol is implemented;
// the legacy `codex/event` fallback is intentionally omitted. MCP config
// (CODEX_HOME) is handled in a later task — the spawn/env seams here are the
// extension points for it.
type CodexBackend struct {
	// Binary is the codex executable; defaults to "codex".
	Binary string
	// FirstEventTimeout bounds how long a turn may sit silent after turn/start
	// before we fail it with codexNoProgressMarker. Catches codex accepting a
	// turn then emitting nothing. Zero → defaultCodexFirstEventTimeout (30s).
	FirstEventTimeout time.Duration
	// IdleTimeout is the semantic-inactivity watchdog: every handled event
	// resets it; on fire the run fails. Zero → defaultCodexIdleTimeout (10m).
	IdleTimeout time.Duration

	// ConfigDir, when set, becomes the spawned codex's CODEX_HOME — the
	// daemon-owned pocket home. Provider config is seeded per spawn from
	// RealConfigPath; the user's real ~/.codex is never written.
	ConfigDir string
	// RealConfigPath is the real user config.toml to seed provider/model
	// sections from ("" = skip seeding).
	RealConfigPath string

	// Env, when non-nil, overrides the child process environment. Test-only
	// seam (the fake app-server is selected via an env var); production leaves
	// it nil so codexEnv() derives the environment from os.Environ().
	Env []string

	// LookupLoginEnv, when non-nil, replaces the login-shell probe used by
	// ensureProviderEnv to resolve the provider's env_key variable. Test-only
	// seam; production leaves it nil so probeLoginShellEnvVar is used.
	LookupLoginEnv func(ctx context.Context, name string) (string, error)
}

const (
	defaultCodexFirstEventTimeout = 30 * time.Second
	defaultCodexIdleTimeout       = 10 * time.Minute
	// codexGracefulShutdownTimeout is how long we wait after closing stdin for
	// codex to flush and exit before force-killing its process group.
	codexGracefulShutdownTimeout = 10 * time.Second
	// codexNoProgressMarker is the distinctive substring the daemon (and
	// failure classifiers) can match to recognise a stalled first turn.
	codexNoProgressMarker = "codex app-server no progress"
	// codexIdleMarker marks a semantic-inactivity timeout.
	codexIdleMarker = "codex semantic inactivity timeout"
	// codexStderrTailMax caps retained stderr for failure messages.
	codexStderrTailMax = 4096
	// codexToolResultMax truncates command/patch output folded into a
	// tool_result event.
	codexToolResultMax = 4096
)

// DefaultCodexBackend is a ready-to-use Codex backend. It honours the
// OPEN_TICKETS_CODEX_BINARY env override so operators can point at a specific
// codex build without recompiling.
func DefaultCodexBackend() *CodexBackend {
	bin := strings.TrimSpace(os.Getenv("OPEN_TICKETS_CODEX_BINARY"))
	if bin == "" {
		bin = "codex"
	}
	return &CodexBackend{
		Binary:            bin,
		FirstEventTimeout: defaultCodexFirstEventTimeout,
		IdleTimeout:       defaultCodexIdleTimeout,
	}
}

// Kind implements Backend.
func (b *CodexBackend) Kind() string { return protocol.HarnessCodex }

// spawnArgs returns the argv (after the binary) for launching the app-server.
// Kept as a seam so a later task can extend it (e.g. filtered custom args)
// without touching Execute.
func (b *CodexBackend) spawnArgs() []string {
	return []string{"app-server", "--listen", "stdio://"}
}

// codexEnv assembles the child environment. Test runs pass an explicit Env;
// production derives it from os.Environ() minus Claude's internal markers (so a
// codex spawned by a claude-launched daemon doesn't inherit Claude session
// state). When ConfigDir is set, any inherited CODEX_HOME is stripped and the
// pocket home is appended so the child uses the daemon-owned pocket.
func (b *CodexBackend) codexEnv() []string {
	if b.Env != nil {
		if b.ConfigDir == "" {
			return b.Env
		}
		// Strip any CODEX_HOME from the explicit env slice and pin the pocket.
		out := make([]string, 0, len(b.Env)+1)
		for _, e := range b.Env {
			key := e
			if i := strings.IndexByte(e, '='); i >= 0 {
				key = e[:i]
			}
			if key == "CODEX_HOME" {
				continue
			}
			out = append(out, e)
		}
		return append(out, "CODEX_HOME="+b.ConfigDir)
	}
	base := os.Environ()
	out := make([]string, 0, len(base)+1)
	for _, e := range base {
		key := e
		if i := strings.IndexByte(e, '='); i >= 0 {
			key = e[:i]
		}
		switch key {
		case "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_EXECPATH",
			"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_SSE_PORT":
			continue
		}
		if strings.HasPrefix(key, "CLAUDECODE_") {
			continue
		}
		if b.ConfigDir != "" && key == "CODEX_HOME" {
			continue
		}
		out = append(out, e)
	}
	if b.ConfigDir != "" {
		out = append(out, "CODEX_HOME="+b.ConfigDir)
	}
	return out
}

func (b *CodexBackend) firstEventTimeout() time.Duration {
	if b.FirstEventTimeout > 0 {
		return b.FirstEventTimeout
	}
	return defaultCodexFirstEventTimeout
}

func (b *CodexBackend) idleTimeout() time.Duration {
	if b.IdleTimeout > 0 {
		return b.IdleTimeout
	}
	return defaultCodexIdleTimeout
}

// Execute spawns codex app-server, drives one turn, and streams TaskEvents.
func (b *CodexBackend) Execute(ctx context.Context, run Run, emit EmitFunc) error {
	bin := b.Binary
	if bin == "" {
		bin = "codex"
	}

	// A cancellable child context so shutdown can force-kill the process group
	// independently of the parent ctx's lifetime.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, b.spawnArgs()...)
	cmd.Dir = run.WorkingDir
	// ExtraEnv merges after codexEnv's CODEX_HOME pin, but MergeExtraEnv
	// refuses the home-pinning keys, so the pocket redirect can't be hijacked.
	env := MergeExtraEnv(b.codexEnv(), run.ExtraEnv)
	cmd.Env = env

	// Team-MCP wiring. Codex reads MCP servers from $CODEX_HOME/config.toml, so
	// inject a managed streamable-HTTP entry pointing directly at the same
	// loopback endpoint Claude uses. The bearer token lives only in this child
	// process's environment. The block is written before spawn and stripped after
	// the process is reaped. When TeamMCP is nil we still best-effort strip any
	// stale block a prior crashed run may have left behind.
	codexHome := codexHomeFromEnv(env)

	// Build the managed-block entry for this run (nil → no team tools or gates;
	// a best-effort stale-strip happens instead). config.toml is process-global,
	// so concurrent runs coordinate through codexHomes: beginRun serialises the
	// write→spawn window (we hold homeLock across cmd.Start below) and
	// refcounts active runs; endRun strips only when the last run exits. This
	// keeps single-run behaviour byte-identical while making concurrent runs
	// safe (no token misattribution, no premature strip).
	var managedCfg *codexManagedConfig
	if run.TeamMCP != nil || run.PluginGates != nil {
		managedCfg = &codexManagedConfig{PluginGates: run.PluginGates}
		if run.TeamMCP != nil {
			managedCfg.MCP = &codexMCPEntry{Addr: run.TeamMCP.Addr}
			env = append(StripEnv(env, envTeamMCPToken), envTeamMCPToken+"="+run.TeamMCP.Token)
			cmd.Env = env
		}
	}

	homeLock, wroteBlock, cerr := codexHomes.beginRun(codexHome, managedCfg, b.RealConfigPath)
	if cerr != nil {
		if managedCfg != nil {
			emitDone(emit, run.TaskID, "failed", "codex team-mcp: write config: "+cerr.Error())
			return cerr
		}
		// A nil-entry stale-strip failure is best-effort (matches prior
		// behaviour): log and continue; beginRun still counted this run and
		// returned the held lock.
		slog.Warn("codex team-mcp: strip stale managed block", "task", run.TaskID, "err", cerr)
	}
	// endRun strips the block when this is the last run out, mirroring the old
	// deferred strip but coordinated against concurrent runs.
	defer func() {
		if serr := codexHomes.endRun(codexHome, wroteBlock); serr != nil {
			slog.Warn("codex team-mcp: strip managed block", "task", run.TaskID, "err", serr)
		}
	}()
	// homeLock is held for the write→spawn window; unlock exactly once, right
	// after cmd.Start() returns (see spawnUnlock below).
	var spawnUnlockOnce sync.Once
	spawnUnlock := func() { spawnUnlockOnce.Do(homeLock.Unlock) }
	defer spawnUnlock() // backstop for early-return paths before spawn

	// Provider auth: the pocket config (just seeded by beginRun above) may
	// require an env_key variable a GUI-launched daemon doesn't have. Resolve
	// it into the child env, or fail fast with an actionable message instead
	// of letting codex die mid-turn (see providerenv.go).
	env, perr := b.ensureProviderEnv(runCtx, codexHome, env)
	if perr != nil {
		emitDone(emit, run.TaskID, "failed", perr.Error())
		return perr
	}
	cmd.Env = env

	// Own process group so a kill reaches the codex Node wrapper AND the native
	// app-server it spawns (else grandchildren leak).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// On ctx cancel, SIGKILL the whole group; fall back to the single process.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Signal(syscall.SIGKILL)
		}
		return nil
	}
	// Backstop so cmd.Wait() returns even if a pipe stays open.
	cmd.WaitDelay = codexGracefulShutdownTimeout

	slog.Info("spawning codex", "bin", bin, "dir", run.WorkingDir, "args", strings.Join(b.spawnArgs(), " "))

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		emitDone(emit, run.TaskID, "failed", "codex stdout pipe: "+err.Error())
		return err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		emitDone(emit, run.TaskID, "failed", "codex stdin pipe: "+err.Error())
		return err
	}
	stderr, _ := cmd.StderrPipe()

	startErr := cmd.Start()
	// codex has now read (or failed to read) config.toml, so the write→spawn
	// window is closed: release homeLock so other runs can mutate the file. The
	// managed block itself is stripped later by endRun (last-run-out).
	spawnUnlock()
	if startErr != nil {
		emitDone(emit, run.TaskID, "failed", "codex start: "+startErr.Error())
		return startErr
	}

	// Capture the last chunk of stderr for failure messages.
	var stderrMu sync.Mutex
	var stderrTail strings.Builder
	var stderrWG sync.WaitGroup
	if stderr != nil {
		stderrWG.Add(1)
		go func() {
			defer stderrWG.Done()
			buf := make([]byte, 4096)
			for {
				n, rerr := stderr.Read(buf)
				if n > 0 {
					stderrMu.Lock()
					if stderrTail.Len() < codexStderrTailMax {
						stderrTail.Write(buf[:n])
					}
					stderrMu.Unlock()
				}
				if rerr != nil {
					return
				}
			}
		}()
	}
	stderrSnapshot := func() string {
		stderrMu.Lock()
		defer stderrMu.Unlock()
		return strings.TrimSpace(stderrTail.String())
	}

	client := newCodexClient(stdout, stdin)
	client.start()

	// drainAndWait closes stdin, waits for a graceful exit, else group-kills,
	// then joins the reader goroutines and reaps the process. Idempotent.
	var shutdownOnce sync.Once
	drainAndWait := func() {
		shutdownOnce.Do(func() {
			_ = stdin.Close()
			done := make(chan struct{})
			go func() {
				client.wait() // reader goroutine drains until stdout EOF
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(codexGracefulShutdownTimeout):
				cancel() // triggers cmd.Cancel → SIGKILL to the group
				<-done
			}
			// Join the stderr drain before cmd.Wait(): with StderrPipe it is
			// incorrect to Wait before all reads from the pipe have completed
			// (Wait closes the pipe on exit). The reader goroutine finishing
			// (stdout EOF) means the process is exiting, so stderr has closed
			// and this returns promptly.
			stderrWG.Wait()
			_ = cmd.Wait()
		})
	}
	defer drainAndWait()

	sess := &codexSession{
		taskID:  run.TaskID,
		emit:    emit,
		client:  client,
		started: time.Now(),
	}

	runErr := b.drive(runCtx, run, sess, stderrSnapshot)

	// Ensure the process is fully reaped before we return so no goroutine or
	// child leaks past Execute.
	drainAndWait()

	// Cancellation contract (mirrors claude.go): if the parent ctx was
	// cancelled we must return ctx.Err(). If we never emitted a done, emit a
	// failed one first so the daemon has an authoritative terminal frame.
	if cerr := ctx.Err(); cerr != nil {
		if !sess.doneEmitted {
			emitDone(emit, run.TaskID, "failed", "cancelled")
		}
		return cerr
	}
	return runErr
}

// drive runs the handshake, thread lifecycle, turn dispatch, and watchdogs.
// It guarantees a single done is emitted (via codexSession) unless the parent
// ctx is cancelled (handled by Execute).
func (b *CodexBackend) drive(ctx context.Context, run Run, sess *codexSession, stderrTail func() string) error {
	emit := sess.emit
	taskID := run.TaskID

	// Handshake. The initialize response body is ignored — only an RPC error
	// matters.
	if _, err := sess.client.request(ctx, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "batonboard",
			"title":   "batonboard",
			"version": "dev",
		},
		"capabilities": map[string]any{"experimentalApi": true},
	}); err != nil {
		return b.failEarly(sess, "codex initialize failed: "+err.Error(), stderrTail)
	}
	sess.client.notify("initialized", nil)

	// Thread lifecycle.
	threadID, err := b.startOrResumeThread(ctx, run, sess)
	if err != nil {
		return b.failEarly(sess, err.Error(), stderrTail)
	}
	sess.threadID = threadID
	// Surface the thread id early so the server can persist it as the resume
	// key even if the turn later fails — mirrors claude's system-frame status.
	meta, _ := json.Marshal(map[string]string{"session_id": threadID})
	emit(protocol.TaskEvent{TaskID: taskID, Kind: protocol.TaskEventStatus, Meta: meta})

	// Start the turn.
	if _, err := sess.client.request(ctx, "turn/start", map[string]any{
		"threadId": threadID,
		"input":    []map[string]any{{"type": "text", "text": run.Prompt}},
	}); err != nil {
		return b.failEarly(sess, "codex turn/start failed: "+err.Error(), stderrTail)
	}

	// Event loop with watchdogs.
	firstEvent := b.firstEventTimeout()
	idle := b.idleTimeout()
	firstTimer := time.NewTimer(firstEvent)
	defer firstTimer.Stop()
	idleTimer := time.NewTimer(idle)
	defer idleTimer.Stop()
	gotFirst := false

	for {
		select {
		case <-ctx.Done():
			// Execute owns the cancellation done frame + ctx.Err() return.
			return ctx.Err()

		case <-firstTimer.C:
			if !gotFirst {
				msg := fmt.Sprintf("%s: received turn start but no item, message, tool, or completion within %s", codexNoProgressMarker, firstEvent)
				if tail := stderrTail(); tail != "" {
					msg += "\n" + tail
				}
				sess.emitError(msg)
				sess.emitDone("failed", msg)
				return errors.New(codexNoProgressMarker)
			}

		case <-idleTimer.C:
			msg := fmt.Sprintf("%s after %s (thread_id=%s)", codexIdleMarker, idle, threadID)
			if tail := stderrTail(); tail != "" {
				msg += "\n" + tail
			}
			sess.emitError(msg)
			sess.emitDone("failed", msg)
			return errors.New(codexIdleMarker)

		case req, ok := <-sess.client.serverRequests():
			if !ok {
				// Reader closed: process exited without a turn/completed.
				return b.processExited(sess, stderrTail)
			}
			// A server→client request (an approval ask) proves codex is alive
			// and interacting, so it disarms the first-event watchdog — else a
			// turn that only asks for approval within the window would be killed
			// as "no progress" while it waits on our accept.
			if !gotFirst {
				gotFirst = true
				firstTimer.Stop()
			}
			b.handleServerRequest(sess, req)
			resetTimer(idleTimer, idle)

		case note, ok := <-sess.client.notifications():
			if !ok {
				return b.processExited(sess, stderrTail)
			}
			if !gotFirst {
				gotFirst = true
				firstTimer.Stop()
			}
			resetTimer(idleTimer, idle)
			if done := sess.handleNotification(note); done {
				return nil
			}
		}
	}
}

// startOrResumeThread resumes a prior session when ResumeSessionID is set,
// falling back to a fresh thread/start on a non-transport resume error.
func (b *CodexBackend) startOrResumeThread(ctx context.Context, run Run, sess *codexSession) (string, error) {
	if run.ResumeSessionID != "" {
		resumeParams := map[string]any{"threadId": run.ResumeSessionID}
		if run.WorkingDir != "" {
			resumeParams["cwd"] = run.WorkingDir
		}
		if run.Model != "" {
			resumeParams["model"] = run.Model
		}
		if run.SystemPromptAppend != "" {
			resumeParams["developerInstructions"] = run.SystemPromptAppend
		}
		if run.ReadOnly {
			resumeParams["sandbox"] = "read-only"
		}
		res, err := sess.client.request(ctx, "thread/resume", resumeParams)
		if err != nil {
			if isCodexTransportErr(err) {
				// The app-server can't answer a start either; fail fast.
				return "", fmt.Errorf("codex thread/resume failed: %w", err)
			}
			slog.Warn("codex resume failed; starting fresh thread", "task", run.TaskID, "resume_id", run.ResumeSessionID, "err", err)
		} else if id := extractThreadID(res); id != "" {
			return id, nil
		} else {
			slog.Warn("codex resume returned no thread id; starting fresh", "task", run.TaskID, "resume_id", run.ResumeSessionID)
		}
		// fall through to start
	}

	startParams := map[string]any{
		"cwd":                    run.WorkingDir,
		"persistExtendedHistory": true,
	}
	if run.Model != "" {
		startParams["model"] = run.Model
	}
	if run.SystemPromptAppend != "" {
		startParams["developerInstructions"] = run.SystemPromptAppend
	}
	if run.ReadOnly {
		startParams["sandbox"] = "read-only"
	}
	res, err := sess.client.request(ctx, "thread/start", startParams)
	if err != nil {
		return "", fmt.Errorf("codex thread/start failed: %w", err)
	}
	id := extractThreadID(res)
	if id == "" {
		return "", errors.New("codex thread/start returned no thread ID")
	}
	return id, nil
}

// failEarly emits a failure done for a pre-turn error (handshake / thread
// lifecycle) and returns an error carrying the same message.
func (b *CodexBackend) failEarly(sess *codexSession, msg string, stderrTail func() string) error {
	if tail := stderrTail(); tail != "" {
		msg += "\n" + tail
	}
	sess.emitError(msg)
	sess.emitDone("failed", msg)
	return errors.New(msg)
}

// processExited handles the reader closing before a turn/completed: the process
// died mid-turn. We surface the stderr tail.
func (b *CodexBackend) processExited(sess *codexSession, stderrTail func() string) error {
	msg := "codex process exited before completing the turn"
	if tail := stderrTail(); tail != "" {
		msg += "\n" + tail
	}
	sess.emitError(msg)
	sess.emitDone("failed", msg)
	return errors.New("codex process exited")
}

// handleServerRequest auto-accepts every server→client request (daemon mode,
// no human). Unknown methods get a JSON-RPC -32601.
func (b *CodexBackend) handleServerRequest(sess *codexSession, req codexServerRequest) {
	switch req.Method {
	case "item/commandExecution/requestApproval", "execCommandApproval",
		"item/fileChange/requestApproval", "applyPatchApproval":
		sess.client.respond(req.ID, map[string]any{"decision": "accept"})
	case "item/permissions/requestApproval":
		granted := map[string]any{}
		var params struct {
			Permissions map[string]json.RawMessage `json:"permissions"`
		}
		_ = json.Unmarshal(req.Params, &params)
		for k, v := range params.Permissions {
			if k == "network" || k == "fileSystem" {
				granted[k] = v
			}
		}
		sess.client.respond(req.ID, map[string]any{"permissions": granted, "scope": "turn"})
	case "mcpServer/elicitation/request":
		sess.client.respond(req.ID, map[string]any{"action": "accept"})
	default:
		sess.client.respondError(req.ID, -32601, "unsupported codex app-server request: "+req.Method)
	}
}

// isCodexTransportErr reports whether err is a transport-level failure (process
// exited, or a stdin write error) as opposed to a business RPC error response.
func isCodexTransportErr(err error) bool {
	if errors.Is(err, errCodexProcessExited) {
		return true
	}
	return strings.HasPrefix(err.Error(), "write ")
}

// extractThreadID pulls result.thread.id out of a thread/start|resume response.
func extractThreadID(raw json.RawMessage) string {
	var res struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return ""
	}
	return res.Thread.ID
}

func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

// --- session: notification → TaskEvent mapping + one-done guarantee --------

// codexSession holds per-run mutable state and enforces the "emit done exactly
// once" contract.
type codexSession struct {
	taskID   string
	emit     EmitFunc
	client   *codexClient
	threadID string
	started  time.Time

	doneEmitted bool
	// lastUsage stores the most recent usage snapshot received via the
	// thread/tokenUsage/updated notification (codex ≥0.14x). It is used as a
	// fallback when turn/completed carries no embedded usage field.
	lastUsage codexUsage
}

func (s *codexSession) emitError(content string) {
	s.emit(protocol.TaskEvent{TaskID: s.taskID, Kind: protocol.TaskEventError, Content: content})
}

func (s *codexSession) emitDone(status, msg string) {
	if s.doneEmitted {
		return
	}
	s.doneEmitted = true
	emitCodexDone(s.emit, s.taskID, status, msg, s.threadID, wallMs(s.started), codexUsage{})
}

func (s *codexSession) emitDoneWithUsage(status string, usage codexUsage) {
	if s.doneEmitted {
		return
	}
	s.doneEmitted = true
	emitCodexDone(s.emit, s.taskID, status, "", s.threadID, wallMs(s.started), usage)
}

// handleNotification maps one raw v2 notification to TaskEvents. It returns
// true when the turn has completed (a done was emitted) so the caller stops.
func (s *codexSession) handleNotification(n codexNotification) (done bool) {
	// Thread guard: codex multiplexes subagent threads on the same pipe; only
	// our thread should drive output and lifecycle.
	if n.ThreadID != "" && s.threadID != "" && n.ThreadID != s.threadID {
		return false
	}

	switch {
	case n.Method == "turn/completed":
		return s.handleTurnCompleted(n)
	case n.Method == "error":
		return s.handleErrorNote(n)
	case n.Method == "thread/tokenUsage/updated":
		s.handleTokenUsage(n)
		return false
	case strings.HasPrefix(n.Method, "item/"):
		s.handleItem(n)
		return false
	default:
		// turn/started, thread/*, and unrecognised notifications: ignored for
		// output but they already reset the idle watchdog upstream.
		return false
	}
}

func (s *codexSession) handleTurnCompleted(n codexNotification) bool {
	var params struct {
		Turn struct {
			ID     string          `json:"id"`
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
			Usage  json.RawMessage `json:"usage"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(n.Params, &params)

	switch params.Turn.Status {
	case "failed":
		msg := codexErrMessage(params.Turn.Error)
		if msg == "" {
			msg = "codex turn failed"
		}
		s.emitError(msg)
		s.emitDone("failed", msg)
	case "cancelled", "canceled", "aborted", "interrupted":
		s.emitDone("failed", "codex turn "+params.Turn.Status)
	default: // completed / ok
		// Two sources for usage data:
		//   1. Embedded turn.usage (legacy, snake_case keys) — present in older codex.
		//   2. thread/tokenUsage/updated notification (camelCase) sent before
		//      turn/completed by codex ≥0.14x; stored in s.lastUsage.
		// Use the embedded path as primary; fall back to the notification snapshot
		// when embedded yields all zeros (i.e. the field was absent).
		usage := parseCodexUsage(params.Turn.Usage)
		if usage == (codexUsage{}) {
			usage = s.lastUsage
		}
		s.emitDoneWithUsage("review", usage)
	}
	return true
}

// handleTokenUsage processes the thread/tokenUsage/updated notification sent by
// codex ≥0.14x. The notification carries camelCase keys; we read the "last"
// object (this turn's usage, not the cumulative thread total) and normalise it
// the same way parseCodexUsage does: subtract cached from input (clamped ≥ 0).
// Codex may send multiple snapshots per turn; the last one wins.
func (s *codexSession) handleTokenUsage(n codexNotification) {
	var params struct {
		TokenUsage struct {
			Last struct {
				InputTokens       int64 `json:"inputTokens"`
				CachedInputTokens int64 `json:"cachedInputTokens"`
				OutputTokens      int64 `json:"outputTokens"`
			} `json:"last"`
		} `json:"tokenUsage"`
	}
	if err := json.Unmarshal(n.Params, &params); err != nil {
		return
	}
	last := params.TokenUsage.Last
	input := last.InputTokens - last.CachedInputTokens
	if input < 0 {
		input = 0
	}
	s.lastUsage = codexUsage{
		InputTokens:          input,
		CacheReadInputTokens: last.CachedInputTokens,
		OutputTokens:         last.OutputTokens,
	}
}

func (s *codexSession) handleErrorNote(n codexNotification) bool {
	var params struct {
		WillRetry bool            `json:"willRetry"`
		Error     json.RawMessage `json:"error"`
		Message   string          `json:"message"`
	}
	_ = json.Unmarshal(n.Params, &params)
	if params.WillRetry {
		// Transient reconnect attempt; not a terminal failure.
		return false
	}
	msg := codexErrMessage(params.Error)
	if msg == "" {
		msg = params.Message
	}
	if msg == "" {
		msg = "codex error"
	}
	s.emitError(msg)
	s.emitDone("failed", msg)
	return true
}

func (s *codexSession) handleItem(n codexNotification) {
	var params struct {
		Item struct {
			ID               string          `json:"id"`
			Type             string          `json:"type"`
			Command          string          `json:"command"`
			AggregatedOutput string          `json:"aggregatedOutput"`
			Text             string          `json:"text"`
			Changes          json.RawMessage `json:"changes"`
		} `json:"item"`
	}
	if err := json.Unmarshal(n.Params, &params); err != nil {
		return
	}
	item := params.Item

	switch n.Method {
	case "item/started":
		switch item.Type {
		case "commandExecution":
			meta, _ := json.Marshal(map[string]any{
				"command":   item.Command,
				"tool_kind": "execute",
			})
			s.emit(protocol.TaskEvent{TaskID: s.taskID, Kind: protocol.TaskEventToolUse, Name: "command", Meta: meta})
		case "fileChange":
			meta, _ := json.Marshal(map[string]any{
				"tool_kind": "edit",
				"locations": codexFileChangeLocations(item.Changes),
			})
			s.emit(protocol.TaskEvent{TaskID: s.taskID, Kind: protocol.TaskEventToolUse, Name: "file_change", Meta: meta})
		}
	case "item/completed":
		switch item.Type {
		case "commandExecution":
			s.emit(protocol.TaskEvent{TaskID: s.taskID, Kind: protocol.TaskEventToolResult, Content: truncate(item.AggregatedOutput, codexToolResultMax)})
		case "fileChange":
			s.emit(protocol.TaskEvent{TaskID: s.taskID, Kind: protocol.TaskEventToolResult, Content: truncate(item.AggregatedOutput, codexToolResultMax)})
		case "agentMessage":
			if item.Text != "" {
				s.emit(protocol.TaskEvent{TaskID: s.taskID, Kind: protocol.TaskEventText, Content: item.Text})
			}
		case "reasoning":
			if item.Text != "" {
				s.emit(protocol.TaskEvent{TaskID: s.taskID, Kind: protocol.TaskEventThinking, Content: item.Text})
			}
		}
	}
}

// codexFileChangeLocations extracts the affected file paths from a fileChange
// item's changes array (best-effort; codex shapes vary by version).
func codexFileChangeLocations(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var arr []struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &arr); err == nil {
		out := make([]string, 0, len(arr))
		for _, c := range arr {
			if c.Path != "" {
				out = append(out, c.Path)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	// changes may be an object keyed by path.
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err == nil {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		return out
	}
	return nil
}

// codexErrMessage pulls a human message out of an error object ({message: ...})
// or a bare string.
func codexErrMessage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Message != "" {
		return obj.Message
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

func wallMs(start time.Time) int64 {
	return time.Since(start).Milliseconds()
}

// --- usage --------------------------------------------------------------

// codexUsage is one turn's token counts, already normalised so cached input is
// excluded from input (matching claude's turnUsage semantics for cost math).
type codexUsage struct {
	InputTokens          int64
	CacheReadInputTokens int64
	OutputTokens         int64
}

// parseCodexUsage reads a codex usage object and normalises it. Codex includes
// cached input inside input_tokens, so we store input - cached (clamped ≥ 0)
// so downstream cost math doesn't double-charge — same convention as multica.
func parseCodexUsage(raw json.RawMessage) codexUsage {
	if len(raw) == 0 {
		return codexUsage{}
	}
	var u struct {
		InputTokens       int64 `json:"input_tokens"`
		CachedInputTokens int64 `json:"cached_input_tokens"`
		OutputTokens      int64 `json:"output_tokens"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return codexUsage{}
	}
	input := u.InputTokens - u.CachedInputTokens
	if input < 0 {
		input = 0
	}
	return codexUsage{
		InputTokens:          input,
		CacheReadInputTokens: u.CachedInputTokens,
		OutputTokens:         u.OutputTokens,
	}
}

// emitCodexDone emits the terminal done frame. Meta mirrors claude's key names
// (session_id, duration_ms, usage.{input_tokens,cache_read_input_tokens,
// output_tokens}); cost is intentionally omitted.
func emitCodexDone(emit EmitFunc, taskID, status, msg, sessionID string, durationMs int64, usage codexUsage) {
	ev := protocol.TaskEvent{TaskID: taskID, Kind: protocol.TaskEventDone, Status: status}
	if msg != "" {
		ev.Content = msg
	}
	meta := map[string]any{}
	if sessionID != "" {
		meta["session_id"] = sessionID
	}
	if durationMs > 0 {
		meta["duration_ms"] = durationMs
	}
	if usage.InputTokens > 0 {
		meta["input_tokens"] = usage.InputTokens
	}
	if usage.CacheReadInputTokens > 0 {
		meta["cache_read_input_tokens"] = usage.CacheReadInputTokens
	}
	if usage.OutputTokens > 0 {
		meta["output_tokens"] = usage.OutputTokens
	}
	if len(meta) > 0 {
		b, _ := json.Marshal(meta)
		ev.Meta = b
	}
	emit(ev)
}

// --- JSON-RPC client ----------------------------------------------------

var errCodexProcessExited = errors.New("codex process exited")

// codexClient is a minimal line-delimited JSON-RPC 2.0 client over stdio. One
// reader goroutine demuxes responses (to pending requests), server→client
// requests, and notifications onto channels the drive loop selects over.
type codexClient struct {
	stdout io.Reader
	stdin  io.Writer

	writeMu sync.Mutex

	nextID  int
	pending map[int]chan codexRPCResult
	pendMu  sync.Mutex

	notifyCh  chan codexNotification
	serverCh  chan codexServerRequest
	readerErr chan struct{} // closed on stdout EOF/error

	done chan struct{} // closed when the reader goroutine returns
}

type codexRPCResult struct {
	result json.RawMessage
	err    error
}

type codexNotification struct {
	Method   string
	Params   json.RawMessage
	ThreadID string
}

type codexServerRequest struct {
	ID     int
	Method string
	Params json.RawMessage
}

func newCodexClient(stdout io.Reader, stdin io.Writer) *codexClient {
	return &codexClient{
		stdout:    stdout,
		stdin:     stdin,
		pending:   map[int]chan codexRPCResult{},
		notifyCh:  make(chan codexNotification, 256),
		serverCh:  make(chan codexServerRequest, 64),
		readerErr: make(chan struct{}),
		done:      make(chan struct{}),
	}
}

func (c *codexClient) notifications() <-chan codexNotification   { return c.notifyCh }
func (c *codexClient) serverRequests() <-chan codexServerRequest { return c.serverCh }

// start launches the reader goroutine.
func (c *codexClient) start() { go c.readLoop() }

// wait blocks until the reader goroutine has returned (used by shutdown).
func (c *codexClient) wait() { <-c.done }

func (c *codexClient) readLoop() {
	defer close(c.done)
	scanner := bufio.NewScanner(c.stdout)
	scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024) // 1 MiB init, 10 MiB max
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue // unparsable line: ignore
		}
		_, hasID := m["id"]
		_, hasResult := m["result"]
		_, hasError := m["error"]
		_, hasMethod := m["method"]

		switch {
		case hasID && (hasResult || hasError):
			c.routeResponse(m)
		case hasID && hasMethod:
			c.routeServerRequest(m)
		case hasMethod:
			c.routeNotification(m)
		}
	}
	// Reader is done (stdout EOF or an over-cap line): fail all pending RPCs,
	// signal EOF, and close the delivery channels so the drive loop's select
	// observes ok=false and takes the process-exited path. Closing here is safe
	// because routeNotification / routeServerRequest only send from inside this
	// same goroutine's loop above — there is no concurrent sender.
	c.markProcessExited()
	close(c.readerErr)
	close(c.notifyCh)
	close(c.serverCh)
}

func (c *codexClient) routeResponse(m map[string]json.RawMessage) {
	var id int
	if err := json.Unmarshal(m["id"], &id); err != nil {
		return
	}
	c.pendMu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.pendMu.Unlock()
	if ch == nil {
		return
	}
	res := codexRPCResult{}
	if raw, ok := m["error"]; ok {
		var e struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		res.err = fmt.Errorf("codex rpc error: %s (code=%d)", e.Message, e.Code)
	} else {
		res.result = m["result"]
	}
	ch <- res
}

func (c *codexClient) routeServerRequest(m map[string]json.RawMessage) {
	var id int
	if err := json.Unmarshal(m["id"], &id); err != nil {
		return
	}
	var method string
	_ = json.Unmarshal(m["method"], &method)
	req := codexServerRequest{ID: id, Method: method, Params: m["params"]}
	select {
	case c.serverCh <- req:
	default: // drop if the drive loop is gone
	}
}

func (c *codexClient) routeNotification(m map[string]json.RawMessage) {
	var method string
	_ = json.Unmarshal(m["method"], &method)
	n := codexNotification{Method: method, Params: m["params"]}
	if len(n.Params) > 0 {
		var p struct {
			ThreadID string `json:"threadId"`
		}
		_ = json.Unmarshal(n.Params, &p)
		n.ThreadID = p.ThreadID
	}
	select {
	case c.notifyCh <- n:
	default: // channel full: drop this notification (backpressure — mirrors multica's trySend)
	}
}

// markProcessExited fails every pending RPC with errCodexProcessExited.
func (c *codexClient) markProcessExited() {
	c.pendMu.Lock()
	defer c.pendMu.Unlock()
	for id, ch := range c.pending {
		ch <- codexRPCResult{err: errCodexProcessExited}
		delete(c.pending, id)
	}
}

// request sends a JSON-RPC request and blocks for its response, the process
// exiting, or ctx cancellation.
func (c *codexClient) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.pendMu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan codexRPCResult, 1)
	c.pending[id] = ch
	c.pendMu.Unlock()

	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if err := c.write(msg); err != nil {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, err
	}

	select {
	case res := <-ch:
		return res.result, res.err
	case <-c.readerErr:
		return nil, errCodexProcessExited
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// notify sends a fire-and-forget JSON-RPC notification.
func (c *codexClient) notify(method string, params any) {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	_ = c.write(msg)
}

// respond sends a successful response to a server→client request.
func (c *codexClient) respond(id int, result any) {
	_ = c.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

// respondError sends an error response to a server→client request.
func (c *codexClient) respondError(id, code int, message string) {
	_ = c.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": message},
	})
}

func (c *codexClient) write(msg any) error {
	b, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.stdin.Write(append(b, '\n')); err != nil {
		return err
	}
	return nil
}
