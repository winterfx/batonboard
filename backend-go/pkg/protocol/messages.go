// Package protocol defines the JSON frame envelope and message payload
// types exchanged on the batonboard WebSocket. It is shared by both the
// server (internal/daemonws) and the daemon (internal/daemonrt). Keep this
// package free of server/daemon imports.
package protocol

import (
	"encoding/json"
	"fmt"
	"time"
)

// Frame is the wire envelope for every WebSocket message. Type identifies
// the payload shape; RequestID is set on RPC-style request/response pairs;
// Payload is the raw payload body.
type Frame struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// Encode marshals body into a Frame and returns the JSON bytes for sending.
func Encode(typ string, body any) ([]byte, error) {
	return encode(typ, "", body)
}

// EncodeReply marshals body into a Frame keyed to requestID.
func EncodeReply(typ, requestID string, body any) ([]byte, error) {
	return encode(typ, requestID, body)
}

func encode(typ, requestID string, body any) ([]byte, error) {
	var payload json.RawMessage
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", typ, err)
		}
		payload = b
	}
	return json.Marshal(Frame{Type: typ, RequestID: requestID, Payload: payload})
}

// Decode parses raw bytes into a Frame.
func Decode(raw []byte) (Frame, error) {
	var f Frame
	if err := json.Unmarshal(raw, &f); err != nil {
		return f, fmt.Errorf("decode frame: %w", err)
	}
	return f, nil
}

// DecodePayload unmarshals a Frame's Payload into out.
func (f Frame) DecodePayload(out any) error {
	if len(f.Payload) == 0 {
		return nil
	}
	return json.Unmarshal(f.Payload, out)
}

// --- Message type constants ---------------------------------------------

// Daemon → server.
const (
	TypeRegister      = "register"
	TypeHeartbeat     = "heartbeat"
	TypeAgentsChanged = "agents_changed"
)

// Server → daemon.
const (
	TypePing                 = "ping"
	TypeRunTask              = "run_task"
	TypeChatMessage          = "chat_message"
	TypeCancelTask           = "cancel_task"
	TypeCleanupTaskWorkspace = "cleanup_task_workspace"

	// Chat mode: dispatch / cancel one agent turn inside a conversation.
	TypeRunConversationTurn    = "run_conversation_turn"
	TypeCancelConversationTurn = "cancel_conversation_turn"
)

// Daemon → server.
const (
	TypeTaskEvent = "task_event"
)

// Server → dashboard.
const (
	TypeRuntimeState = "runtime_state"
)

// Server → daemon RPC requests and daemon → server RPC responses. Each
// request carries a fresh request_id on the Frame; the daemon echoes the
// same request_id on its resp:* reply.
const (
	TypeReqListDir      = "req:list_dir"
	TypeRespListDir     = "resp:list_dir"
	TypeReqValidateDir  = "req:validate_dir"
	TypeRespValidateDir = "resp:validate_dir"
	TypeReqRemoveDir    = "req:remove_dir"
	TypeRespRemoveDir   = "resp:remove_dir"

	// Capability discovery: scans the daemon-host's ~/.claude and
	// <workspace>/.claude for installed plugins, skills, and MCP servers.
	TypeReqDiscoverCapabilities  = "req:discover_capabilities"
	TypeRespDiscoverCapabilities = "resp:discover_capabilities"

	// Personal connector store: plugin credentials configured by the user,
	// held in a 0600 file on the daemon host. The server proxies these RPCs
	// for the UI and persists nothing; list returns names only, never values.
	TypeReqConnectorList    = "req:connector_list"
	TypeRespConnectorList   = "resp:connector_list"
	TypeReqConnectorSet     = "req:connector_set"
	TypeRespConnectorSet    = "resp:connector_set"
	TypeReqConnectorDelete  = "req:connector_delete"
	TypeRespConnectorDelete = "resp:connector_delete"

	// Env probe: given env-var names, report whether an agent spawned by this
	// daemon would see each one satisfied — from the personal connector store,
	// the claude settings.json env block, or the daemon process env. Presence
	// and provenance only, never values. Lets the SPA show marketplace-plugin
	// requirement status against the host that would actually run the agent.
	TypeReqEnvProbe  = "req:env_probe"
	TypeRespEnvProbe = "resp:env_probe"

	// Marketplace list: shells out `claude plugin list --available --json`
	// on the daemon-host. The daemon caches the result for 30s.
	TypeReqMarketplaceList  = "req:marketplace_list"
	TypeRespMarketplaceList = "resp:marketplace_list"

	// Marketplace install: shells out `claude plugin install <id> --scope ...`
	// on the daemon-host. Can take minutes — callers must use a long RPC
	// timeout. Project-scope installs run with cwd = workspace_path.
	TypeReqMarketplaceInstall  = "req:marketplace_install"
	TypeRespMarketplaceInstall = "resp:marketplace_install"

	// Uninstall project plugins: enumerate installed_plugins.json for
	// project-scope entries bound to a workspace and shell out
	// `claude plugin uninstall <key> --scope project -y` (cwd=workspace)
	// for each — symmetric with marketplace_install. Sent on agent delete,
	// before the working dir is removed, so the project-scope records and
	// the workspace's enabledPlugins switch are cleaned up.
	TypeReqUninstallProjectPlugins  = "req:uninstall_project_plugins"
	TypeRespUninstallProjectPlugins = "resp:uninstall_project_plugins"

	// Marketplace remove: shells out `claude plugin marketplace remove <name>`
	// on the daemon-host. Idempotent — "not found" is treated as success.
	// The server fans this out to every runtime a user owns when they
	// delete a sidebar marketplace_source, since each runtime keeps its
	// own ~/.claude registry independently.
	TypeReqMarketplaceRemove  = "req:marketplace_remove"
	TypeRespMarketplaceRemove = "resp:marketplace_remove"

	// Marketplace update: enumerate installed plugins via `claude plugin
	// list --json`, filter to the ones whose id ends with `@<name>`, then
	// shell `claude plugin update <id>` for each unique pluginId. The
	// server fans this out after a sidebar marketplace_source's git pull
	// so the user's "Sync" click also refreshes the plugin payload Claude
	// actually loads (claude's plugin cache lives separately from
	// batonboard's marketplace cache — sync alone wouldn't update it).
	TypeReqMarketplaceUpdate  = "req:marketplace_update"
	TypeRespMarketplaceUpdate = "resp:marketplace_update"

	// Resolve workspace file: given a per-task workspace and a path reference
	// taken from transcript text, return the actual file path on disk. The
	// daemon tries the literal join first, then walks the workspace tree to
	// match by relative-path suffix / basename, so a deep-link works even when
	// the referenced path doesn't sit exactly where the text said.
	TypeReqResolveWorkspaceFile  = "req:resolve_workspace_file"
	TypeRespResolveWorkspaceFile = "resp:resolve_workspace_file"

	// Session JSONL read: fetch the raw Claude transcript file for a
	// given session_id off the daemon's host. Used at task-archive
	// time to copy ~/.claude/projects/<encoded-cwd>/<sid>.jsonl to the
	// server so we can render a tracecc report later (client-side)
	// without the daemon needing to be online.
	TypeReqReadSessionJSONL  = "req:read_session_jsonl"
	TypeRespReadSessionJSONL = "resp:read_session_jsonl"

	// Forget credentials: server → daemon, fire-and-forget. Tells the
	// daemon to delete its local credentials.json and exit, so a `reset`
	// (which revokes the runtime's token server-side) leaves the daemon
	// with no stale creds — the next `daemon run` re-pairs cleanly.
	TypeForgetCredentials = "forget_credentials"

	// Agent plan: chat mode's built-in task router. The server sends a planning
	// prompt (the @-mentioned agents' capabilities + the user's request); the
	// daemon runs a one-shot `claude -p` (no plugins, JSON output) in the
	// workspace and returns the raw model output, which the server parses into
	// an ordered per-agent allocation. Used only when a message targets multiple
	// agents.
	TypeReqAgentPlan  = "req:agent_plan"
	TypeRespAgentPlan = "resp:agent_plan"

	// Team tool-call RPC. NOTE: this pair flows the REVERSE direction of the
	// other req:* pairs — the DAEMON sends req:team_call when an agent invokes an
	// MCP team tool (delegate, list_teammates, …), and the SERVER replies
	// resp:team_call on the same RequestID.
	TypeReqTeamCall  = "req:team_call"
	TypeRespTeamCall = "resp:team_call"

	// Plugin GC: server → daemon, fire-and-forget fan-out. Asks the daemon to
	// remove every pocket-installed plugin not in Keep (the union of all agents'
	// declared capabilities at trigger time). Sent after any agent mutation that
	// changes the capabilities set, and after agent deletion. Old daemons that
	// don't recognise this type log-and-ignore it (wire compat).
	TypeReqGCPlugins  = "req:gc_plugins"
	TypeRespGCPlugins = "resp:gc_plugins"
)

// ReqAgentPlan asks the daemon to run the one-shot planning model.
type ReqAgentPlan struct {
	WorkspacePath string `json:"workspace_path"`
	Prompt        string `json:"prompt"`
	// Harness identifies the agent CLI backend. Empty string means claude.
	Harness string `json:"harness,omitempty"`
	// Model is populated by the planner-settings feature. Empty string means the CLI's default model.
	Model string `json:"model,omitempty"`
}

// RespAgentPlan carries the planner's raw output (expected to be the JSON
// allocation the server's prompt asked for) or an error.
type RespAgentPlan struct {
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

// ReqTeamCall is one team-tool invocation by an in-flight conversation turn.
// Token is the per-turn bearer the server minted at dispatch; it identifies
// (conversation, turn, agent) so the model can't spoof its identity.
type ReqTeamCall struct {
	Token string          `json:"token"`
	Tool  string          `json:"tool"`
	Args  json.RawMessage `json:"args,omitempty"`
}

// RespTeamCall carries a team tool's outcome. Exactly one field is set:
// Result (success text for the model), ToolError (a business error the model
// should see as an isError tool_result — e.g. unknown agent name — and may
// correct in-turn), or Error (channel/auth failure; surfaces as a hard tool
// failure).
type RespTeamCall struct {
	Result    string `json:"result,omitempty"`
	ToolError string `json:"tool_error,omitempty"`
	Error     string `json:"error,omitempty"`
}

// MaxSessionJSONLBytes caps the per-archive transcript at 10 MB.
// Bigger sessions are refused — see daemonrt session_files handler.
const MaxSessionJSONLBytes = 10 * 1024 * 1024

// ReqReadSessionJSONL asks the daemon to locate and read the Claude
// session transcript for SessionID. WorkingDir is the agent's working
// directory; the daemon uses it as a hint to find the encoded project
// folder under ~/.claude/projects/. Falls back to a glob if the
// encoded-path heuristic misses.
type ReqReadSessionJSONL struct {
	SessionID  string `json:"session_id"`
	WorkingDir string `json:"working_dir"`
}

// RespReadSessionJSONL carries the raw JSONL bytes back. Content is
// base64-encoded automatically by encoding/json for `[]byte`. Error
// codes used: "session_not_found", "file_too_large", "read_failed".
type RespReadSessionJSONL struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Content []byte `json:"content,omitempty"`
	Size    int    `json:"size,omitempty"`
}

// ReqDiscoverCapabilities asks the daemon to discover installed Claude
// plugins/skills/MCPs in the user's home and optionally a project workspace.
type ReqDiscoverCapabilities struct {
	Workspace string `json:"workspace,omitempty"`
}

// ConnectorEntry is one stored personal connector value's metadata. The
// value itself never crosses the wire back to the server.
type ConnectorEntry struct {
	Name      string `json:"name"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// ReqConnectorList asks the daemon for its stored connector names.
type ReqConnectorList struct{}

// RespConnectorList carries the store's entries (names + timestamps only).
type RespConnectorList struct {
	Values []ConnectorEntry `json:"values"`
}

// ReqConnectorSet stores one personal connector value on the daemon host.
// The plaintext rides this frame once (server → daemon over the paired WS)
// and lands in the daemon's 0600 store; the server keeps nothing.
type ReqConnectorSet struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ReqConnectorDelete removes one stored value. Idempotent.
type ReqConnectorDelete struct {
	Name string `json:"name"`
}

// ReqEnvProbe asks the daemon which of the named env vars a spawned agent
// would see satisfied. Names ride the frame; values never ride back.
type ReqEnvProbe struct {
	Names []string `json:"names"`
}

// EnvProbeResult is one name's probe outcome. Source is "connectors",
// "claude-settings", or "process-env" — same vocabulary as capability
// preflight's EnvCheck.
type EnvProbeResult struct {
	Name      string `json:"name"`
	Satisfied bool   `json:"satisfied"`
	Source    string `json:"source,omitempty"`
}

// RespEnvProbe carries one result per requested name, in request order.
type RespEnvProbe struct {
	Results []EnvProbeResult `json:"results"`
}

// RespConnectorOK acknowledges a set/delete. Error is non-empty on failure.
type RespConnectorOK struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// ReqMarketplaceList asks the daemon to enumerate available marketplace
// plugins via `claude plugin list --available --json`.
type ReqMarketplaceList struct {
	Refresh bool `json:"refresh"`
}

// ReqMarketplaceInstall asks the daemon to install a plugin from the
// marketplace. Scope is "user" | "project" | "local"; project scope
// requires WorkspacePath to be set.
//
// PreregisterMarketplaceURL is set when the plugin originates from a sidebar
// marketplace_source the user added in batonboard — Claude CLI doesn't yet
// know about that source globally. When set, the daemon runs
// `claude plugin marketplace add <url>` first (idempotent: a no-op if Claude
// already has it) and only then runs `claude plugin install <pluginId>`.
// Empty URL means "install a plugin Claude already knows about", same as the
// original behavior.
type ReqMarketplaceInstall struct {
	PluginID                  string `json:"pluginId"`
	Scope                     string `json:"scope"`
	WorkspacePath             string `json:"workspacePath,omitempty"`
	PreregisterMarketplaceURL string `json:"preregisterMarketplaceUrl,omitempty"`
}

// ReqUninstallProjectPlugins asks the daemon to undo every project-scope
// plugin install bound to WorkspacePath (cwd-matched in installed_plugins.json)
// via `claude plugin uninstall <key> --scope project -y`. Sent on agent
// delete before the working dir is removed.
type ReqUninstallProjectPlugins struct {
	WorkspacePath string `json:"workspacePath"`
}

// RespUninstallProjectPlugins reports the per-plugin uninstall outcome.
// Removed holds the plugin keys that uninstalled cleanly; Errors carries
// "<key>: <message>" strings for failures. Both empty means the workspace
// had no project-scope plugins — not an error.
type RespUninstallProjectPlugins struct {
	Removed []string `json:"removed"`
	Errors  []string `json:"errors,omitempty"`
}

// ReqMarketplaceRemove asks the daemon to deregister a marketplace from
// Claude CLI's global registry. Name is the canonical marketplaceName as
// it appears in `claude plugin list` (i.e., the manifest's "name" field).
type ReqMarketplaceRemove struct {
	Name string `json:"name"`
}

// ReqMarketplaceUpdate asks the daemon to update every installed plugin
// whose id ends with `@<Marketplace>` to its latest version. Used by the
// server's background sync fan-out so a `Sync` click on a sidebar source
// also refreshes the plugin copies Claude actually loads.
type ReqMarketplaceUpdate struct {
	Marketplace string `json:"marketplace"`
}

// RespMarketplaceUpdate reports the per-plugin update outcome. Updated
// holds the pluginIds that ran update successfully; Errors carries
// "<pluginId>: <message>" strings for the ones that failed. Both empty
// means "no installed plugins matched this marketplace" — not an error.
type RespMarketplaceUpdate struct {
	Updated []string `json:"updated"`
	Errors  []string `json:"errors,omitempty"`
}

// ReqGCPlugins asks the daemon to remove every pocket-installed plugin not
// in Keep (the union of all agents' capabilities at trigger time).
type ReqGCPlugins struct {
	Keep []string `json:"keep"`
}

// RespGCPlugins reports one GC pass (mirrors capabilities.GCResult).
type RespGCPlugins struct {
	ClaudeRemoved []string `json:"claude_removed"`
	CodexRemoved  []string `json:"codex_removed"`
	CodexSkipped  bool     `json:"codex_skipped"`
	Errors        []string `json:"errors,omitempty"`
}

// ReqResolveWorkspaceFile asks the daemon to resolve Ref (a path as it
// appeared in transcript text) to a real file under the task Workspace.
type ReqResolveWorkspaceFile struct {
	Workspace string `json:"workspace"`
	Ref       string `json:"ref"`
}

// RespResolveWorkspaceFile carries the resolved absolute path. Found=false
// when nothing under the workspace matches.
type RespResolveWorkspaceFile struct {
	Path  string `json:"path,omitempty"`
	Found bool   `json:"found"`
}

// Capability / marketplace responses are intentionally not defined here —
// server handlers pass `*json.RawMessage` as the RPC out parameter and
// forward the daemon's JSON verbatim to the SPA, so the wire shape stays
// in sync with the `internal/capabilities` package on the daemon side
// without duplication.

// --- Payload types ------------------------------------------------------

// Harness identifies which agent CLI drives a run. Closed vocabulary; the
// empty string means claude everywhere (wire compat with old peers).
const (
	HarnessClaude = "claude"
	HarnessCodex  = "codex"
)

// NormalizeHarness maps the empty string to claude and passes other values
// through (validation is ValidHarness's job).
func NormalizeHarness(s string) string {
	if s == "" {
		return HarnessClaude
	}
	return s
}

// ValidHarness reports whether s ("" allowed, meaning claude) is a known kind.
func ValidHarness(s string) bool {
	switch NormalizeHarness(s) {
	case HarnessClaude, HarnessCodex:
		return true
	}
	return false
}

// Capability is one CLI installation reported by a daemon. It's a
// capability list, not a user agent binding — the latter is the agents
// table in P4.
type Capability struct {
	Kind    string `json:"kind"`              // "claude" or "codex" (probed CLIs)
	Version string `json:"version,omitempty"` // best-effort from `--version`
	// PluginSupport reports whether the harness's plugin subsystem is available
	// on this runtime (codex needs a plugin-aware CLI version); servers/UIs
	// soft-gate capabilities on it.
	PluginSupport bool `json:"plugin_support,omitempty"`
}

// Register is the first frame the daemon sends after WS upgrade. Server
// validates runtime_id matches the runtime the daemon token is bound to.
type Register struct {
	RuntimeID     string       `json:"runtime_id"`
	Hostname      string       `json:"hostname,omitempty"`
	OS            string       `json:"os,omitempty"`
	Arch          string       `json:"arch,omitempty"`
	Capabilities  []Capability `json:"capabilities,omitempty"`
	DaemonVersion string       `json:"daemon_version,omitempty"`
}

// Heartbeat is sent periodically by the daemon. Server updates
// runtimes.last_seen_at and broadcasts runtime_state to dashboards.
type Heartbeat struct {
	RuntimeID string    `json:"runtime_id"`
	Sent      time.Time `json:"sent"`
}

// AgentsChanged is sent when the daemon detects a change in installed
// CLI capabilities (e.g. user upgraded claude).
type AgentsChanged struct {
	RuntimeID    string       `json:"runtime_id"`
	Capabilities []Capability `json:"capabilities"`
}

// Ping is server → daemon liveness; the daemon doesn't reply, but reading
// from the socket keeps the underlying TCP from idle-timing out.
type Ping struct {
	Sent time.Time `json:"sent"`
}

// RunTask asks the daemon to execute one agent run for a task. The agent is a
// pure manifest now — no working directory. The daemon builds a per-task
// workspace from TaskID (~/.batonboard/tasks/<task_id>) fresh: it mkdirs the
// dir, writes AgentDescription into its CLAUDE.md, installs the declared
// Capabilities project-scope, and runs claude there. It reports the absolute
// workspace path back via a status task_event so the server can persist it.
// Chat/retry re-derive the same workspace from TaskID.
type RunTask struct {
	TaskID  string `json:"task_id"`
	AgentID string `json:"agent_id"`
	// Capabilities is the agent's declared marketplace plugin IDs (installed
	// project-scope into the task workspace). AgentDescription is the operator's
	// standing role text, written into the task workspace's CLAUDE.md.
	Capabilities []string `json:"capabilities,omitempty"`
	// CapabilityMarketplaceURLs are the git URLs of the marketplaces those
	// Capabilities come from. The daemon registers them with the CLI before the
	// per-task project-scope install so a plugin from a marketplace this runtime
	// hasn't seen still installs. The server owns the pluginId→source mapping.
	CapabilityMarketplaceURLs []string `json:"capability_marketplace_urls,omitempty"`
	AgentDescription          string   `json:"agent_description,omitempty"`
	Prompt                    string   `json:"prompt"`
	ResumeSessionID           string   `json:"resume_session_id,omitempty"`
	// Sandbox is the agent's per-agent filesystem-sandbox setting. A nil
	// pointer means "unspecified" (older server) — the daemon falls back to
	// its own default rather than silently running unsandboxed.
	Sandbox *bool `json:"sandbox,omitempty"`
	// Model, when non-empty, is passed as --model to the claude CLI. Used
	// with cc-switch proxy to route to different providers per agent.
	Model string `json:"model,omitempty"`
	// Harness identifies the agent CLI backend. Empty string means claude.
	Harness string `json:"harness,omitempty"`
	// Attachments are user-uploaded files that ride this dispatch. The daemon
	// writes them into <workspace>/attachments/ before spawning the CLI so the
	// agent can read them like any workspace file (both harnesses can view
	// images this way). The server caps individual file size, so the inline
	// payload stays well under the WS read limit (64MB both directions).
	Attachments []Attachment `json:"attachments,omitempty"`
}

// Attachment is one user-uploaded file carried inline in a dispatch frame.
// Data is raw file bytes (base64 on the wire via encoding/json).
type Attachment struct {
	Name   string `json:"name"`
	Data   []byte `json:"data"`
	SHA256 string `json:"sha256,omitempty"`
}

// ChatMessage continues an in-review task with a new user prompt. The daemon
// re-derives the task workspace from TaskID and resumes the prior session
// (via ResumeSessionID, if known) so claude picks up where it left off.
type ChatMessage struct {
	TaskID                    string   `json:"task_id"`
	AgentID                   string   `json:"agent_id"`
	Capabilities              []string `json:"capabilities,omitempty"`
	CapabilityMarketplaceURLs []string `json:"capability_marketplace_urls,omitempty"`
	AgentDescription          string   `json:"agent_description,omitempty"`
	Content                   string   `json:"content"`
	ResumeSessionID           string   `json:"resume_session_id,omitempty"`
	// Sandbox mirrors RunTask.Sandbox: the agent's per-agent sandbox setting,
	// nil when unspecified.
	Sandbox *bool  `json:"sandbox,omitempty"`
	Model   string `json:"model,omitempty"`
	// Harness identifies the agent CLI backend. Empty string means claude.
	Harness string `json:"harness,omitempty"`
	// Attachments mirrors RunTask.Attachments (RunChat funnels into Run).
	Attachments []Attachment `json:"attachments,omitempty"`
}

// CancelTask aborts an in-flight RunTask. Idempotent; unknown task IDs
// are ignored by the daemon.
type CancelTask struct {
	TaskID string `json:"task_id"`
}

// RunConversationTurn dispatches one agent turn inside a chat-mode
// conversation. Unlike RunTask it does NOT own a per-task workspace: it runs
// in the shared WorkspacePath the user chose for the conversation (which may
// be a real repo). Each @-mentioned agent keeps its own claude session
// (ResumeSessionID, keyed per (conversation, agent) server-side) and gets its
// own plugins via PluginDirs — session-only --plugin-dir installs, so several
// agents can share one workspace without their plugin sets colliding and
// without ever writing the workspace's own .claude. The agent role is injected
// via AgentDescription (--append-system-prompt), not a CLAUDE.md write.
type RunConversationTurn struct {
	ConversationID string `json:"conversation_id"`
	// MessageID is the user message that triggered this turn. The daemon
	// stamps it (and ConversationID) onto every emitted TaskEvent so the
	// server can correlate the stream back to the conversation.
	MessageID string `json:"message_id"`
	// TurnID uniquely identifies this turn. The daemon keys its running-process
	// map by TurnID (not by conversation), so several turns of ONE conversation
	// can run concurrently (a parallel read-only stage) without cancelling each
	// other. Stamped onto emitted events so the UI can route each parallel
	// stream to its own lane.
	TurnID  string `json:"turn_id"`
	AgentID string `json:"agent_id"`
	// Capabilities is the @-mentioned agent's declared marketplace plugin IDs.
	// The daemon resolves them to local install paths and loads them via
	// session-only --plugin-dir (NOT a project-scope install). The plugin
	// install paths live on the daemon host's filesystem, which is why the
	// server sends keys, not paths.
	Capabilities []string `json:"capabilities,omitempty"`
	// CapabilityMarketplaceURLs are the git URLs the Capabilities come from, so
	// the daemon can preregister a marketplace it hasn't seen before resolving.
	CapabilityMarketplaceURLs []string `json:"capability_marketplace_urls,omitempty"`
	AgentDescription          string   `json:"agent_description,omitempty"`
	WorkspacePath             string   `json:"workspace_path"`
	Prompt                    string   `json:"prompt"`
	ResumeSessionID           string   `json:"resume_session_id,omitempty"`
	Sandbox                   *bool    `json:"sandbox,omitempty"`
	// TurnToken is the per-turn bearer for team MCP tools: the daemon puts it
	// in the injected --mcp-config's Authorization header, and team tool calls
	// carry it back so the server knows which turn (conversation/agent) is
	// calling. Empty ⇒ team tools are not injected for this turn.
	TurnToken string `json:"turn_token,omitempty"`
	Model     string `json:"model,omitempty"`
	// Harness identifies the agent CLI backend. Empty string means claude.
	Harness string `json:"harness,omitempty"`
	// Attachments are user-uploaded files staged for this conversation; the
	// daemon writes them into the shared workspace under attachments/ before
	// the turn's CLI starts. Only the first dispatched turn of a batch carries
	// them (the workspace is shared, so one write serves every agent).
	Attachments []Attachment `json:"attachments,omitempty"`
	// HandoffFiles are no longer sent: over-long handoff-baton entries now cite
	// their source message id, and the fetch_message team tool returns the full
	// text on demand (no .handoff/ spill files).
	//
	// Deprecated: kept one release cycle so an older server driving a newer
	// daemon (or vice versa) still decodes cleanly; remove after that.
	HandoffFiles []Attachment `json:"handoff_files,omitempty"`
}

// CancelConversationTurn aborts in-flight turns for a conversation. AgentID
// empty = every turn of the conversation; set = only that agent's turns (an
// agent-scoped stop — the rest of the batch keeps running). Idempotent;
// unknown conversation IDs are ignored.
type CancelConversationTurn struct {
	ConversationID string `json:"conversation_id"`
	AgentID        string `json:"agent_id,omitempty"`
}

// CleanupTaskWorkspace tells the daemon to tear down a per-task
// workspace: uninstall the workspace's project-scope plugins (so
// installed_plugins.json doesn't keep dead projectPath rows) and then
// rm -rf TaskWorkspacePath. The server sends this on archive and delete.
// Best effort — the daemon logs errors but doesn't roll back the DB state.
type CleanupTaskWorkspace struct {
	TaskID            string `json:"task_id"`
	TaskWorkspacePath string `json:"task_workspace_path,omitempty"`
}

// TaskEvent kinds — closed enum.
const (
	TaskEventText       = "text"        // assistant text segment (Content set)
	TaskEventThinking   = "thinking"    // assistant thinking (Content set)
	TaskEventToolUse    = "tool_use"    // tool call (Name + Meta carry args)
	TaskEventToolResult = "tool_result" // tool reply (Content set)
	TaskEventStatus     = "status"      // session_id / model / etc. (Meta carries info)
	TaskEventError      = "error"       // run-level error (Content set)
	TaskEventDone       = "done"        // terminal frame: Status = "review"|"done"|"failed"
)

// TaskEvent is one row in the streaming output of a RunTask. The daemon
// emits these in order; the server persists checkpoints (text segments,
// tool calls/results, errors, done) and fans them out to dashboard WSs
// for that user.
type TaskEvent struct {
	TaskID  string          `json:"task_id"`
	Kind    string          `json:"kind"` // TaskEvent* constant
	Content string          `json:"content,omitempty"`
	Name    string          `json:"name,omitempty"`   // tool name for tool_use
	Status  string          `json:"status,omitempty"` // set on `done`: "review" | "done" | "failed"
	Meta    json.RawMessage `json:"meta,omitempty"`   // free-form (session_id, usage, etc.)
	// ConversationID/MessageID are set instead of TaskID when the event comes
	// from a chat-mode conversation turn (see RunConversationTurn). The server
	// persists and fans out by ConversationID whenever it is non-empty.
	ConversationID string `json:"conversation_id,omitempty"`
	MessageID      string `json:"message_id,omitempty"`
	// TurnID is the per-turn id (see RunConversationTurn.TurnID). Stamped on
	// conversation events so the UI can route concurrent parallel-stage streams
	// into separate lanes.
	TurnID string `json:"turn_id,omitempty"`
	// AgentID identifies which agent authored this conversation event. The
	// daemon stamps it from the turn's RunConversationTurn.AgentID so the server
	// attributes output and stores the resumable session per agent — needed when
	// one user message fans out to several agents. Empty = the raw/default agent
	// (plain claude, no plugins), whose session lives on the conversation.
	AgentID string `json:"agent_id,omitempty"`
}

// ReqListDir asks the daemon to list one directory level.
type ReqListDir struct {
	Path string `json:"path"` // "" means "list the configured roots"
}

// DirEntry is one row in a directory listing.
type DirEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
}

// RespListDir is the daemon's reply to ReqListDir. Path is the absolute,
// cleaned path the daemon resolved. If Error is non-empty the listing
// failed and Entries/Roots/Path are not authoritative.
type RespListDir struct {
	Path    string     `json:"path,omitempty"`
	Entries []DirEntry `json:"entries"`
	// Roots is set when Path is "" — daemon returns its configured
	// browse_roots so the dashboard can present them as the top level.
	Roots []string `json:"roots,omitempty"`
	Error string   `json:"error,omitempty"`
}

// ReqValidateDir asks the daemon whether a path is acceptable as a
// working_dir for an agent (inside browse_roots, writable).
//
// If Create is true and the target path is missing, the daemon mkdirs it
// (only after the browse_roots check passes — never outside the allow
// list). Used by the Create-Agent flow so a fresh /tmp/agents/<slug>
// works without a manual mkdir.
type ReqValidateDir struct {
	Path   string `json:"path"`
	Create bool   `json:"create,omitempty"`
}

// RespValidateDir is the daemon's reply.
type RespValidateDir struct {
	Path  string `json:"path"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// ReqRemoveDir asks the daemon to rm -rf a directory inside browse_roots.
// Used by the Delete-Agent flow when the operator opts in to clean up the
// throwaway workspace. The daemon refuses any path that doesn't resolveSafe
// (outside browse_roots, symlinked, or equal to a configured root itself).
type ReqRemoveDir struct {
	Path string `json:"path"`
}

// RespRemoveDir is the daemon's reply. OK=true when the directory is gone
// (including the already-not-there case — idempotent).
type RespRemoveDir struct {
	Path  string `json:"path"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// RuntimeState is the server → dashboard summary of a single runtime.
// The dashboard merges these into a map keyed by RuntimeID.
type RuntimeState struct {
	RuntimeID    string       `json:"runtime_id"`
	Name         string       `json:"name"`
	Hostname     string       `json:"hostname,omitempty"`
	OS           string       `json:"os,omitempty"`
	Arch         string       `json:"arch,omitempty"`
	Status       string       `json:"status"` // "online" | "offline"
	LastSeenAt   string       `json:"last_seen_at,omitempty"`
	Capabilities []Capability `json:"capabilities,omitempty"`

	// DaemonVersion is the build version the daemon last reported on its
	// register frame; LatestVersion is the version of the daemon binaries the
	// server serves (independent of the server's own version); UpdateAvailable
	// is set when the two concrete versions differ so the portal can prompt the
	// user to update the daemon.
	DaemonVersion   string `json:"daemon_version,omitempty"`
	LatestVersion   string `json:"latest_version,omitempty"`
	UpdateAvailable bool   `json:"update_available,omitempty"`
	// InstallCommand is the same-origin one-liner that reinstalls/updates the
	// daemon in place (curl <server>/install.sh | sh), set only when
	// UpdateAvailable. Same-origin and unauthenticated, so it's always valid —
	// unlike an external release link, which can 404 for a non-tag build.
	InstallCommand string `json:"install_command,omitempty"`
}
