// Package agentkind adapts external agent CLIs (Claude, Codex, …) to a
// common streaming interface the daemon can dispatch through. Each backend
// translates the agent's native stream into protocol.TaskEvent values.
//
// The daemon owns process lifecycle; backends only need to wire stdin /
// stdout / stderr. Cancellation is via the ctx passed to Execute.
package agentkind

import (
	"context"
	"errors"
	"fmt"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// TeamMCP holds the coordinates of the daemon's loopback team-MCP endpoint
// for one conversation turn. Non-nil causes Execute to point the agent at that
// endpoint (authenticated by Token); the rendering is per-backend — claude
// injects an inline HTTP server via --mcp-config, while codex writes a managed
// [mcp_servers.*] block into its CODEX_HOME config.toml (codex reads MCP
// servers only from that file, not from a flag).
type TeamMCP struct {
	Addr  string // "127.0.0.1:<port>"
	Token string // per-turn bearer token
}

// Run describes one agent execution requested by the server.
type Run struct {
	TaskID    string
	AgentKind string
	// WorkingDir is the per-task workspace the agent runs in (its cwd). The
	// daemon builds it fresh from the task manifest; there is no agent-owned
	// base directory anymore.
	WorkingDir string
	Prompt     string
	// ResumeSessionID, when non-empty, asks the backend to resume a prior
	// agent session (Claude --resume, Codex equivalent) so chat-style
	// follow-ups stay in context.
	ResumeSessionID string
	// Sandbox, when non-nil, overrides the backend's default filesystem-sandbox
	// setting for this run (the agent's per-agent toggle). Nil leaves the
	// backend default in effect.
	Sandbox *bool
	// PluginDirs are local plugin directories (or .zip paths) to load for this
	// run only, via --plugin-dir (repeatable). Chat mode injects each
	// @-mentioned agent's own plugins here so multiple agents share one
	// workspace without their plugin sets colliding; the workspace's own
	// .claude is never touched. Empty for task runs (which install plugins
	// project-scope into their own per-task workspace instead).
	PluginDirs []string
	// SystemPromptAppend, when non-empty, is appended to the system prompt via
	// --append-system-prompt. Chat mode injects the agent's role this way
	// instead of writing CLAUDE.md, since several agents share one workspace.
	SystemPromptAppend string
	// SettingSources selects which on-disk setting scopes claude loads
	// (--setting-sources). Nil keeps the task default ("project"). A non-nil
	// pointer is passed through verbatim; chat mode passes a pointer to "" so
	// NO disk settings load — the agent's plugins come purely from PluginDirs
	// and its role from SystemPromptAppend, so the user's real repo .claude is
	// never read.
	SettingSources *string
	// TeamMCP, when non-nil, injects an inline --mcp-config JSON pointing this
	// run at the daemon's loopback team-MCP endpoint. Session-only; plugin MCP
	// servers still load (no --strict-mcp-config). Nil → no --mcp-config flag.
	TeamMCP *TeamMCP
	// ReadOnly, when true, passes --permission-mode plan instead of
	// --dangerously-skip-permissions. Used by the planner so it can inspect
	// code without being able to mutate the workspace.
	ReadOnly bool
	// Model, when non-empty, is passed as --model to the CLI. Used with a
	// cc-switch proxy to route to different providers per agent.
	Model string
	// MaxTurns, when non-empty, caps this run's agentic turns (--max-turns),
	// overriding the backend-level default. The planner passes "1": a routing
	// decision must be answered in a single turn, so a model that wanders off
	// into tool calls can't spend a second turn collecting their results.
	// Codex has no equivalent flag and ignores this field.
	MaxTurns string
	// DisallowedTools hides the named built-in tools from this run
	// (--disallowedTools). The planner uses it to strip the agentic tools —
	// routing needs no tools at all. Codex ignores this field (its planner
	// containment comes from the read-only sandbox and PluginGates).
	DisallowedTools []string
	// PluginGates is the codex plugin enable table for this spawn: every
	// plugin installed in the codex pocket home, true for the agent's
	// capabilities and explicit false for the rest. Written into the pocket
	// config.toml's managed block before spawn (codex ignores -c overrides
	// for plugins; config.toml is read once at process start). nil means
	// "don't manage gates this spawn". Claude ignores this field.
	PluginGates map[string]bool
	// ExtraEnv is merged into the spawned CLI's environment, after the
	// settings.json overlay but before the pocket-home pins (CLAUDE_CONFIG_DIR
	// / CODEX_HOME), so it can't hijack the agent's home. The daemon puts the
	// dispatch's connector credentials here — already filtered to the env
	// names the run's plugins declare — which is how a plugin's .mcp.json
	// ${VAR} references and its skills' CLI shell-outs see team-stored
	// tokens. Never written to disk.
	ExtraEnv map[string]string
}

// EmitFunc is called by a backend for every event it observes. It must
// be safe to call from the backend's reader goroutine. The daemon
// supplies an EmitFunc that wraps each event in a Frame and writes it
// to the server WS.
type EmitFunc func(ev protocol.TaskEvent)

// Backend executes one Run and emits events synchronously until the
// run finishes or ctx is cancelled. Implementations must:
//
//   - emit a `done` event exactly once before returning (status=review/done/failed)
//   - return ctx.Err() on cancellation (the daemon will still treat the
//     emitted `done`/`error` as authoritative)
type Backend interface {
	Kind() string
	Execute(ctx context.Context, run Run, emit EmitFunc) error
}

// Registry holds the available backends, looked up by AgentKind.
type Registry struct {
	byKind map[string]Backend
}

// NewRegistry builds a Registry from the given backends.
func NewRegistry(backends ...Backend) *Registry {
	r := &Registry{byKind: map[string]Backend{}}
	for _, b := range backends {
		r.byKind[b.Kind()] = b
	}
	return r
}

// ErrUnknownKind is returned by Registry.Lookup when no backend handles
// the requested agent kind.
var ErrUnknownKind = errors.New("unknown agent kind")

// Lookup returns the backend for a kind, or ErrUnknownKind.
func (r *Registry) Lookup(kind string) (Backend, error) {
	b, ok := r.byKind[kind]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownKind, kind)
	}
	return b, nil
}

// Kinds returns the registered kinds (for diagnostic logs).
func (r *Registry) Kinds() []string {
	out := make([]string, 0, len(r.byKind))
	for k := range r.byKind {
		out = append(out, k)
	}
	return out
}
