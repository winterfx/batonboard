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
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// ClaudeBackend spawns `claude -p --output-format stream-json` in the
// run's WorkingDir and translates each JSON line into a TaskEvent.
type ClaudeBackend struct {
	// Binary is the claude executable; defaults to "claude".
	Binary string
	// MaxTurns sets --max-turns (empty → no flag, i.e. unlimited turns).
	// Runs are bounded by the daemon's wall-clock task timeout instead, so a
	// turn cap would only truncate legitimate long work; default is empty.
	MaxTurns string
	// DangerouslySkipPermissions adds --dangerously-skip-permissions.
	// Default true — the daemon's whitelist already constrains
	// working_dir, and the user opted into running agents on this box.
	DangerouslySkipPermissions bool
	// Sandbox enables Claude's OS-level filesystem sandbox (macOS Seatbelt
	// / Linux bubblewrap), confining writes to the task working dir and the
	// global config dir. Default true. Unlike --dangerously-skip-permissions
	// (which only suppresses prompts), the OS sandbox is a hard boundary the
	// model can't talk its way past — the two compose. See buildSandboxSettings.
	Sandbox bool
	// Debug enables claude's debug mode (--debug). Empty → no flag.
	// A value of "1"/"true" passes a bare --debug; any other value is
	// passed as the category filter, e.g. "api,hooks".
	Debug string
	// ConfigDir, when set, becomes the spawned claude's CLAUDE_CONFIG_DIR —
	// the daemon-owned home, so agent sessions never read or write the host
	// user's real ~/.claude. Auth/network env still arrives fresh from the
	// real settings.json via MergeSettingsEnv (env injection, no file copies).
	ConfigDir string
}

// DefaultClaudeBackend is a ready-to-use Claude backend.
func DefaultClaudeBackend() *ClaudeBackend {
	return &ClaudeBackend{
		Binary: "claude",
		// Unlimited turns by default; the daemon's task timeout is the backstop.
		// Set OPEN_TICKETS_CLAUDE_MAX_TURNS to reinstate a hard turn cap.
		MaxTurns:                   strings.TrimSpace(os.Getenv("OPEN_TICKETS_CLAUDE_MAX_TURNS")),
		DangerouslySkipPermissions: true,
		Sandbox:                    !envDisabled(os.Getenv("OPEN_TICKETS_CLAUDE_SANDBOX")),
		Debug:                      os.Getenv("OPEN_TICKETS_CLAUDE_DEBUG"),
	}
}

// envDisabled reports whether an env var explicitly turns a default-on
// feature off. Empty (unset) keeps the default; "0"/"false"/"off"/"no"
// disable it.
func envDisabled(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "0", "false", "off", "no":
		return true
	default:
		return false
	}
}

// Kind implements Backend.
func (c *ClaudeBackend) Kind() string { return "claude" }

// claudeTeamMCPConfig builds the inline --mcp-config JSON that points one
// agent run at the daemon's team-MCP endpoint, authenticated by turnToken.
// json.Marshal (not Sprintf) guarantees token/addr can never break the JSON;
// map key order is alphabetical per encoding/json's deterministic output.
func claudeTeamMCPConfig(addr, turnToken string) string {
	cfg := map[string]any{"mcpServers": map[string]any{"team": map[string]any{
		"headers": map[string]string{"Authorization": "Bearer " + turnToken},
		"type":    "http",
		"url":     "http://" + addr + "/mcp",
	}}}
	b, _ := json.Marshal(cfg)
	return string(b)
}

// redactArgs masks secret-bearing flag values (--mcp-config embeds a
// per-turn bearer token) so spawn logging never leaks credentials.
func redactArgs(args []string) []string {
	out := make([]string, len(args))
	copy(out, args)
	for i := 0; i < len(out)-1; i++ {
		if out[i] == "--mcp-config" {
			out[i+1] = "[redacted]"
		}
	}
	return out
}

// buildArgs constructs the full argument list that Execute passes to the claude
// binary. It is an unexported method so tests can call it directly without
// spawning a process. The error return is non-nil only when the sandbox
// settings overlay path resolution fails; callers that don't need sandbox args
// may ignore that path (Execute already does via a slog.Warn fallback).
func (c *ClaudeBackend) buildArgs(run Run) ([]string, error) {
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		// Move per-machine sections (cwd, env, git status, memory paths) out of
		// the system prompt into the first user message. This keeps the big
		// system+tools prefix byte-identical across every run — critical for
		// chat mode, where many agents share ONE workspace and any file write
		// changing git status would otherwise bust the system-prompt cache for
		// the other agents. Applies with --append-system-prompt (only ignored
		// with --system-prompt, which we never pass).
		"--exclude-dynamic-system-prompt-sections",
	}
	// Setting sources. Task runs default to "project" — load only the per-task
	// workspace's settings.json (the daemon prepares it with the agent's
	// enabledPlugins etc.), not the daemon host's own user/local settings, so
	// each task's config is deterministic and isolated. Chat runs pass a
	// pointer to "" to load NO disk settings at all: their plugins arrive via
	// --plugin-dir and role via --append-system-prompt, so the shared
	// workspace's own .claude (a real repo's, possibly) never leaks in.
	if run.SettingSources != nil {
		args = append(args, "--setting-sources", *run.SettingSources)
	} else {
		args = append(args, "--setting-sources", "project")
	}
	// Session-only plugin loads (chat mode): each --plugin-dir adds one plugin
	// for this run without writing any settings.json, so several agents can
	// share one workspace with disjoint plugin sets.
	for _, dir := range run.PluginDirs {
		args = append(args, "--plugin-dir", dir)
	}
	// Session-only MCP servers (chat mode's team tools). See Run.TeamMCP.
	// Disallowed tools accumulate into ONE --disallowedTools occurrence: the
	// flag is variadic and a repeated occurrence would override the first.
	disallowed := append([]string(nil), run.DisallowedTools...)
	if run.TeamMCP != nil {
		args = append(args, "--mcp-config", claudeTeamMCPConfig(run.TeamMCP.Addr, run.TeamMCP.Token))
		// Hide claude's built-in agent-team SendMessage: teammates in this
		// conversation are separate claude processes orchestrated by the
		// server, so the native tool can never reach them ("not reachable").
		// Cross-agent work must go through the team MCP's delegate tool.
		disallowed = append(disallowed, "SendMessage")
	}
	if len(disallowed) > 0 {
		args = append(args, "--disallowedTools")
		args = append(args, disallowed...)
	}
	// Inject the agent role without writing CLAUDE.md into the (possibly
	// shared) workspace.
	if run.SystemPromptAppend != "" {
		args = append(args, "--append-system-prompt", run.SystemPromptAppend)
	}
	// ReadOnly uses --permission-mode plan so the planner can inspect code
	// without being able to mutate the workspace. For all other runs use
	// --dangerously-skip-permissions as before (zero change in behaviour).
	if run.ReadOnly {
		args = append(args, "--permission-mode", "plan")
	} else if c.DangerouslySkipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	sandbox := c.Sandbox
	if run.Sandbox != nil {
		sandbox = *run.Sandbox
	}
	if sandbox && run.WorkingDir != "" {
		if overlay, err := buildSandboxSettings(run.WorkingDir, c.ConfigDir); err != nil {
			slog.Warn("sandbox settings build failed; running unsandboxed", "task", run.TaskID, "err", err)
		} else {
			// --settings merges this overlay over the workspace/user
			// settings.json for this session only (keys we omit keep their
			// file values), so we add the sandbox boundary without rewriting
			// any on-disk settings.
			args = append(args, "--settings", overlay)
		}
	}
	var debugFile string
	switch strings.ToLower(c.Debug) {
	case "", "0", "false", "off":
		// disabled
	default:
		if strings.ToLower(c.Debug) == "1" || strings.ToLower(c.Debug) == "true" {
			args = append(args, "--debug")
		} else {
			args = append(args, "--debug", c.Debug)
		}
		// --debug-file writes claude's debug log to a file in the task's
		// working dir (it implicitly enables debug mode too).
		debugFile = filepath.Join(run.WorkingDir, "claude-debug.log")
		args = append(args, "--debug-file", debugFile)
	}
	// Run-level turn cap wins over the backend-level default (env-configured).
	maxTurns := c.MaxTurns
	if run.MaxTurns != "" {
		maxTurns = run.MaxTurns
	}
	if maxTurns != "" {
		args = append(args, "--max-turns", maxTurns)
	}
	if run.Model != "" {
		args = append(args, "--model", run.Model)
	}
	if run.ResumeSessionID != "" {
		args = append(args, "--resume", run.ResumeSessionID)
	}
	return args, nil
}

// buildEnv constructs the child env: overlay the user's settings env block,
// then the run's ExtraEnv (connector credentials — they win over ambient env
// so a stale host-level token doesn't shadow the team-stored one), then strip
// CLAUDE_CONFIG_DIR so neither the inherited env nor any override can hijack
// sessions, then pin the pocket home.
func (c *ClaudeBackend) buildEnv(run Run) []string {
	env := MergeExtraEnv(MergeSettingsEnv(os.Environ()), run.ExtraEnv)
	env = StripEnv(env, "CLAUDE_CONFIG_DIR")
	if c.ConfigDir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+c.ConfigDir)
	}
	return env
}

// Execute spawns claude, parses stream-json, emits TaskEvents.
func (c *ClaudeBackend) Execute(ctx context.Context, run Run, emit EmitFunc) error {
	bin := c.Binary
	if bin == "" {
		bin = "claude"
	}
	args, _ := c.buildArgs(run)

	// Derive debugFile for the spawn log line (mirrors buildArgs logic).
	var debugFile string
	switch strings.ToLower(c.Debug) {
	case "", "0", "false", "off":
		// disabled
	default:
		debugFile = filepath.Join(run.WorkingDir, "claude-debug.log")
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = run.WorkingDir
	cmd.Env = c.buildEnv(run)
	// Own process group so a cancel kills claude AND its children (in-flight
	// Bash commands, MCP servers) — the default CommandContext cancel SIGKILLs
	// only the direct child, orphaning whatever it spawned so the work keeps
	// running after Stop. Mirrors the codex backend.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	// Backstop so cmd.Wait() can't hang forever on a pipe some out-of-group
	// grandchild still holds open.
	cmd.WaitDelay = 10 * time.Second
	slog.Info("spawning claude", "bin", bin, "dir", run.WorkingDir, "cmd", strings.Join(redactArgs(cmd.Args), " "), "debug_file", debugFile)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		emitDone(emit, run.TaskID, "failed", "stdout pipe: "+err.Error())
		return err
	}
	stderr, _ := cmd.StderrPipe()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		emitDone(emit, run.TaskID, "failed", "stdin pipe: "+err.Error())
		return err
	}
	if err := cmd.Start(); err != nil {
		emitDone(emit, run.TaskID, "failed", "start: "+err.Error())
		return err
	}

	// resultCh is closed by parseStream when the assistant emits its
	// first "result" event, signalling that the turn is complete. We
	// then close stdin so the process exits cleanly.
	resultCh := make(chan struct{})

	go func() {
		slog.Info("claude stdin prompt", "task_id", run.TaskID, "prompt", run.Prompt)
		msg, _ := json.Marshal(map[string]any{
			"type":    "user",
			"message": map[string]string{"role": "user", "content": run.Prompt},
		})
		_, _ = stdin.Write(append(msg, '\n'))
		// Wait for the result signal or context cancellation, then close
		// stdin so claude exits.
		select {
		case <-resultCh:
		case <-ctx.Done():
		}
		_ = stdin.Close()
	}()

	// Drain stderr in the background so the pipe doesn't fill up.
	var stderrTail strings.Builder
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stderr.Read(buf)
			if n > 0 {
				if stderrTail.Len() < 2048 {
					stderrTail.Write(buf[:n])
				}
			}
			if err != nil {
				return
			}
		}
	}()

	sessionID, durationMs, usage := parseStream(stdout, run.TaskID, emit, resultCh)
	waitErr := cmd.Wait()

	if waitErr != nil {
		stderrStr := strings.TrimSpace(stderrTail.String())
		// A manual cancel (task cancel, chat stop, agent-scoped cancel) kills
		// the process group, so claude's exit reads as the alarming
		// "signal: killed" — but the user asked for it. Mirror the codex
		// backend: no error frame, just a terminal done with "cancelled".
		if errors.Is(ctx.Err(), context.Canceled) {
			slog.Info("claude cancelled", "task", run.TaskID)
			emitDoneWithSession(emit, run.TaskID, "failed", "cancelled", sessionID, durationMs, usage)
			return waitErr
		}
		// A DeadlineExceeded ctx means the daemon's wall-clock task timeout
		// fired and killed claude — surface that plainly instead of the opaque
		// "signal: killed".
		content := fmt.Sprintf("claude exited: %v\n%s", waitErr, stderrStr)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			content = fmt.Sprintf("task exceeded its time budget and was terminated\n%s", stderrStr)
		}
		slog.Warn("claude failed", "task", run.TaskID, "err", waitErr, "ctx_err", ctx.Err(), "stderr", stderrStr)
		emit(protocol.TaskEvent{
			TaskID:  run.TaskID,
			Kind:    protocol.TaskEventError,
			Content: content,
		})
		emitDoneWithSession(emit, run.TaskID, "failed", "", sessionID, durationMs, usage)
		return waitErr
	}

	emitDoneWithSession(emit, run.TaskID, "review", "", sessionID, durationMs, usage)
	return nil
}

// parseStream reads stream-json from r and emits TaskEvents. Returns the
// last session_id seen (best-effort for downstream resumption).
// resultCh is signalled (once) when the first "result" event arrives,
// indicating the assistant has finished its turn.
func parseStream(r io.Reader, taskID string, emit EmitFunc, resultCh chan<- struct{}) (string, int64, turnUsage) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024) // 4 MiB lines (large tool results)
	var sessionID string
	var durationMs int64
	var usage turnUsage
	resultSent := false
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var evt rawEvent
		if err := json.Unmarshal(line, &evt); err != nil {
			continue
		}
		if evt.SessionID != "" {
			sessionID = evt.SessionID
		}
		// The terminal "result" event carries the turn's measured wall-clock
		// plus token usage and cost, which we fold into the done frame.
		if evt.Type == "result" {
			if evt.DurationMs > 0 {
				durationMs = evt.DurationMs
			}
			usage = parseTurnUsage(evt)
		}
		dispatch(taskID, evt, emit)
		// Signal that the assistant finished its turn so the caller can
		// close stdin and let the process exit gracefully.
		if evt.Type == "result" && !resultSent {
			close(resultCh)
			resultSent = true
		}
	}
	return sessionID, durationMs, usage
}

// fileEditTools is the set of Claude tool names that mutate files. For these,
// dispatch injects "tool_kind":"edit" and "locations":[...full paths] into the
// emitted Meta so consumers (handoff baton, UI) can identify file mutations
// without re-parsing the tool name. All original input keys are preserved.
var fileEditTools = map[string]bool{
	"Write": true, "Edit": true, "MultiEdit": true, "NotebookEdit": true,
}

// toolUseMeta builds the Meta map for a tool_use event. For file-editing tools
// the map is augmented with tool_kind and locations; for every other tool it is
// identical to {"input": rawInput} so existing consumers see no change.
func toolUseMeta(name string, rawInput json.RawMessage) map[string]any {
	base := map[string]any{"input": rawInput}
	if !fileEditTools[name] {
		return base
	}
	// Parse the input to extract the file path under any of the known keys.
	var inp map[string]any
	if err := json.Unmarshal(rawInput, &inp); err != nil {
		return base
	}
	var loc string
	for _, k := range []string{"file_path", "notebook_path", "path"} {
		if v, ok := inp[k].(string); ok && v != "" {
			loc = v
			break
		}
	}
	if loc == "" {
		return base
	}
	base["tool_kind"] = "edit"
	base["locations"] = []string{loc}
	return base
}

func dispatch(taskID string, evt rawEvent, emit EmitFunc) {
	switch evt.Type {
	case "system":
		if evt.SessionID != "" {
			meta, _ := json.Marshal(map[string]string{"session_id": evt.SessionID})
			emit(protocol.TaskEvent{TaskID: taskID, Kind: protocol.TaskEventStatus, Meta: meta})
		}
	case "assistant":
		if evt.Message == nil {
			return
		}
		for _, b := range evt.Message.Content {
			switch b.Type {
			case "text":
				if b.Text != "" {
					emit(protocol.TaskEvent{TaskID: taskID, Kind: protocol.TaskEventText, Content: b.Text})
				}
			case "thinking":
				if b.Thinking != "" {
					emit(protocol.TaskEvent{TaskID: taskID, Kind: protocol.TaskEventThinking, Content: b.Thinking})
				}
			case "tool_use":
				meta, _ := json.Marshal(toolUseMeta(b.Name, b.Input))
				emit(protocol.TaskEvent{TaskID: taskID, Kind: protocol.TaskEventToolUse, Name: b.Name, Meta: meta})
			}
		}
	case "user":
		if evt.Message == nil {
			return
		}
		for _, b := range evt.Message.Content {
			if b.Type == "tool_result" {
				emit(protocol.TaskEvent{TaskID: taskID, Kind: protocol.TaskEventToolResult, Content: stringifyToolContent(b.Content)})
			}
		}
	case "result":
		// Emit the turn's usage/cost live so dashboards can show it before the
		// terminal done frame lands. Same shape (cost_usd + token keys) the
		// done frame carries, so the frontend parses one format.
		if u := parseTurnUsage(evt); u.any() {
			if meta, err := json.Marshal(u); err == nil {
				emit(protocol.TaskEvent{TaskID: taskID, Kind: protocol.TaskEventStatus, Meta: meta})
			}
		}
	}
}

func emitDone(emit EmitFunc, taskID, status, msg string) {
	ev := protocol.TaskEvent{TaskID: taskID, Kind: protocol.TaskEventDone, Status: status}
	if msg != "" {
		ev.Content = msg
	}
	emit(ev)
}

func emitDoneWithSession(emit EmitFunc, taskID, status, msg, sessionID string, durationMs int64, usage turnUsage) {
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
	// Token usage / cost for this turn; the server accumulates these onto the
	// task so the conversation's running total survives reloads. Omit zeros
	// so a Codex or pre-result failure adds nothing.
	if usage.InputTokens > 0 {
		meta["input_tokens"] = usage.InputTokens
	}
	if usage.OutputTokens > 0 {
		meta["output_tokens"] = usage.OutputTokens
	}
	if usage.CacheCreationInputTokens > 0 {
		meta["cache_creation_input_tokens"] = usage.CacheCreationInputTokens
	}
	if usage.CacheReadInputTokens > 0 {
		meta["cache_read_input_tokens"] = usage.CacheReadInputTokens
	}
	if usage.CostUSD > 0 {
		meta["cost_usd"] = usage.CostUSD
	}
	if len(meta) > 0 {
		b, _ := json.Marshal(meta)
		ev.Meta = b
	}
	emit(ev)
}

func stringifyToolContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var arr []map[string]any
	if err := json.Unmarshal(raw, &arr); err == nil {
		parts := make([]string, 0, len(arr))
		for _, item := range arr {
			if v, ok := item["text"].(string); ok && v != "" {
				parts = append(parts, v)
				continue
			}
			b, _ := json.Marshal(item)
			parts = append(parts, string(b))
		}
		return strings.Join(parts, "\n")
	}
	return string(raw)
}

// claudeConfigDir returns the directory claude reads/writes config from:
// $CLAUDE_CONFIG_DIR if set, else ~/.claude. Empty if the home dir can't be
// resolved and CLAUDE_CONFIG_DIR is unset.
func claudeConfigDir() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// buildSandboxSettings returns an inline settings JSON (for `--settings`) that
// turns on claude's OS-level sandbox and confines writes to the task workspace
// and the global config dir — everything else is read-only. Reads are left at
// the sandbox's defaults so the toolchain (compilers, node_modules,
// git-over-ssh) keeps working; the meaningful boundary here is on writes.
//
// allowUnsandboxedCommands:false removes the model's escape hatch (it can't
// retry a blocked command outside the sandbox). failIfUnavailable:false keeps
// the daemon usable on platforms without a sandbox (e.g. Linux lacking
// bubblewrap): it warns and runs unsandboxed there rather than refusing every
// task. Production runs on macOS, where Seatbelt is always available.
func buildSandboxSettings(workingDir, configDir string) (string, error) {
	absWork, err := filepath.Abs(workingDir)
	if err != nil {
		return "", err
	}
	allowWrite := []string{absWork}
	cfg := configDir
	if cfg == "" {
		cfg = claudeConfigDir()
	}
	if cfg != "" {
		allowWrite = append(allowWrite, cfg)
	}

	overlay := map[string]any{
		"sandbox": map[string]any{
			"enabled":                  true,
			"failIfUnavailable":        false,
			"allowUnsandboxedCommands": false,
			"filesystem": map[string]any{
				"allowWrite": allowWrite,
			},
		},
	}
	b, err := json.Marshal(overlay)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// MergeSettingsEnv overlays the env block of the user's claude settings.json
// (read via CLAUDE_CONFIG_DIR or ~/.claude/settings.json) onto the given env.
//
// The harness only injects settings.json env into bash commands run by an
// interactive claude session; a claude spawned by the daemon for a task does
// not get that treatment for its own subprocesses unless the variables are
// already present in the OS environment. Skills like the Jira CLI read creds
// straight from os.Getenv (ATLASSIAN_DOMAIN/EMAIL/API_TOKEN), so without this
// they fail with "Missing required environment variables". Settings values win
// over the inherited env to match how a normally-launched claude would see them.
func MergeSettingsEnv(env []string) []string {
	settingsEnv := SettingsEnv()
	if len(settingsEnv) == 0 {
		return env
	}

	merged := make([]string, 0, len(env)+len(settingsEnv))
	for _, e := range env {
		key := e[:strings.IndexByte(e, '=')]
		if _, override := settingsEnv[key]; override {
			continue // replaced below
		}
		merged = append(merged, e)
	}
	for k, v := range settingsEnv {
		merged = append(merged, k+"="+v)
	}
	return merged
}

// SettingsEnv returns the env block of the user's claude settings.json (read
// via CLAUDE_CONFIG_DIR or ~/.claude/settings.json), or nil when the file is
// missing, unparseable, or has no env block. This is the same block
// MergeSettingsEnv overlays at spawn, exposed separately so capability
// preflight can answer "would the agent see this variable?" without
// materializing a full environment.
func SettingsEnv() map[string]string {
	dir := claudeConfigDir()
	if dir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return nil
	}
	var settings struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil
	}
	return settings.Env
}

// MergeExtraEnv overlays extra (name → value) onto env, replacing existing
// entries. The home-pinning keys (CLAUDE_CONFIG_DIR, CODEX_HOME) are refused
// so dispatch-supplied env can never redirect an agent's config home; the
// backends pin those themselves after this merge.
func MergeExtraEnv(env []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return env
	}
	merged := make([]string, 0, len(env)+len(extra))
	for _, e := range env {
		key := e
		if i := strings.IndexByte(e, '='); i > 0 {
			key = e[:i]
		}
		if _, override := extra[key]; override {
			continue
		}
		merged = append(merged, e)
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "" || k == "CLAUDE_CONFIG_DIR" || k == "CODEX_HOME" {
			continue
		}
		merged = append(merged, k+"="+extra[k])
	}
	return merged
}

// StripEnv returns env without any entry whose KEY= prefix matches one of
// keys. Used to defensively drop harness-home overrides (CLAUDE_CONFIG_DIR,
// CODEX_HOME) inherited from the daemon's own environment before a spawn
// sets its own value — otherwise a daemon launched from a polluted shell
// would silently hijack every agent session into that home.
//
// Note: stripping CLAUDE_CONFIG_DIR from the child env is a defense against
// a hijacked daemon-process env; however, MergeSettingsEnv reads the
// settings.json from claudeConfigDir() — which honors the daemon process's
// own CLAUDE_CONFIG_DIR — so env-block values could still come from an
// attacker-controlled settings.json. This is acceptable: the daemon's own
// launch env is trusted operationally.
func StripEnv(env []string, keys ...string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		i := strings.IndexByte(e, '=')
		if i > 0 && slices.Contains(keys, e[:i]) {
			continue
		}
		out = append(out, e)
	}
	return out
}

type rawEvent struct {
	Type       string          `json:"type"`
	SessionID  string          `json:"session_id,omitempty"`
	Subtype    string          `json:"subtype,omitempty"`
	Message    *rawMessage     `json:"message,omitempty"`
	Usage      json.RawMessage `json:"usage,omitempty"`
	DurationMs int64           `json:"duration_ms,omitempty"` // wall-clock the CLI measured for the turn
	// TotalCostUSD is the CLI's own cost estimate for the turn (result event
	// only). 0 for subscription/OAuth runs where the CLI reports no cost.
	TotalCostUSD float64 `json:"total_cost_usd,omitempty"`
}

// turnUsage is one turn's token counts (from the result event's `usage`
// object) plus the CLI's cost estimate. JSON tags match claude's usage keys
// so a single struct both parses the CLI output and serializes into the
// TaskEvent meta the server persists/forwards.
type turnUsage struct {
	InputTokens              int64   `json:"input_tokens,omitempty"`
	OutputTokens             int64   `json:"output_tokens,omitempty"`
	CacheCreationInputTokens int64   `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int64   `json:"cache_read_input_tokens,omitempty"`
	CostUSD                  float64 `json:"cost_usd,omitempty"`
}

// parseTurnUsage reads the token counts from a result event's `usage` object
// and pairs them with the event's cost estimate.
func parseTurnUsage(evt rawEvent) turnUsage {
	var u turnUsage
	if len(evt.Usage) > 0 {
		_ = json.Unmarshal(evt.Usage, &u)
	}
	u.CostUSD = evt.TotalCostUSD
	return u
}

// any reports whether the turn carried any usage/cost worth surfacing.
func (u turnUsage) any() bool {
	return u.InputTokens > 0 || u.OutputTokens > 0 ||
		u.CacheCreationInputTokens > 0 || u.CacheReadInputTokens > 0 || u.CostUSD > 0
}

type rawMessage struct {
	Content []rawBlock `json:"content"`
}

type rawBlock struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	Thinking string          `json:"thinking,omitempty"`
	Name     string          `json:"name,omitempty"`
	Input    json.RawMessage `json:"input,omitempty"`
	Content  json.RawMessage `json:"content,omitempty"`
}
