// Thin fetch wrapper that always sends cookies and parses JSON.
// Auth errors short-circuit to "unauthenticated" so callers can route to /login.
import { withBase } from '../lib/base'

export class AuthError extends Error {
  constructor() { super('unauthenticated') }
}

// ApiError surfaces the structured `{error, message}` body the Go
// handlers return so callers can branch on `code` without parsing
// message strings. Falls back gracefully when the body isn't JSON.
export class ApiError extends Error {
  status: number
  code: string
  detail?: string
  constructor(status: number, code: string, detail?: string) {
    super(detail ? `${code}: ${detail}` : code)
    this.status = status
    this.code = code
    this.detail = detail
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  // FormData bodies must NOT get an explicit Content-Type — the browser sets
  // multipart/form-data with the boundary itself.
  const headers: Record<string, string> =
    init?.body && !(init.body instanceof FormData) ? { 'Content-Type': 'application/json' } : {}
  const res = await fetch(withBase(path), { credentials: 'include', ...init, headers: { ...headers, ...(init?.headers as Record<string, string> | undefined) } })
  if (res.status === 401) throw new AuthError()
  if (!res.ok) {
    const body = await res.text().catch(() => '')
    let code = res.statusText || 'request_failed'
    let detail: string | undefined
    if (body) {
      try {
        const parsed = JSON.parse(body) as { error?: unknown; message?: unknown }
        if (parsed && typeof parsed === 'object') {
          if (typeof parsed.error === 'string') code = parsed.error
          if (typeof parsed.message === 'string') detail = parsed.message
          if (!detail && code === (res.statusText || 'request_failed')) detail = body
        } else {
          detail = body
        }
      } catch {
        detail = body
      }
    }
    throw new ApiError(res.status, code, detail)
  }
  if (res.status === 204) return undefined as T
  return (await res.json()) as T
}

export interface Me {
  id: string
  email: string
  name?: string
  avatar_url?: string
  // Only the hardcoded admin account may edit team-wide settings.
  is_admin?: boolean
  // local is true on the single-user desktop build (DEV_AUTH_BYPASS_EMAIL set).
  // Desktop-only affordances key off it.
  local?: boolean
  // chat_enabled gates chat mode: always true on desktop, true on team
  // servers deployed with CHAT_ENABLED.
  chat_enabled?: boolean
  // native_links is true when the server can open external URLs with the OS
  // (Wails desktop build). The SPA then routes link clicks through
  // POST /api/native/open-url because WKWebView drops target="_blank".
  native_links?: boolean
}

export interface PairingPreview {
  code: string
  hostname: string
  os: string
  arch: string
  status: 'pending' | 'approved' | 'consumed'
  expires_at: string
  already_mine: boolean
}

export interface PairingApprove {
  runtime_id: string
  callback_url: string
}

export interface Agent {
  id: string
  name: string
  description?: string
  capabilities: string[]
  preferred_runtime_id?: string
  visibility: 'private' | 'public'
  // owned is false for public agents belonging to other users (read-only).
  owned: boolean
  is_default: boolean
  max_concurrent: number
  status: string
  sandbox: boolean
  model?: string
  // harness is always present from the server ("claude" | "codex").
  harness: 'claude' | 'codex'
  created_at: string
}

export interface DirEntry {
  name: string
  is_dir: boolean
}

export interface ListDirResult {
  path?: string
  entries?: DirEntry[]
  roots?: string[]
  error?: string
}

export interface CreateAgentInput {
  name: string
  description?: string
  capabilities?: string[]
  preferred_runtime_id?: string
  visibility?: 'private' | 'public'
  is_default?: boolean
  max_concurrent?: number
  sandbox?: boolean
  model?: string
  harness?: 'claude' | 'codex'
}

// availableHarnesses returns the set of harness kinds ("claude", "codex")
// that have at least one online runtime advertising that capability kind.
// Both harnesses are treated symmetrically: a kind is present in the result
// only when at least one runtime with status "online" advertises it via its
// capabilities array.  Neither "claude" nor "codex" is unconditionally seeded.
export function availableHarnesses(runtimes: Iterable<{ status: string; capabilities?: { kind: string }[] }>): Set<string> {
  const result = new Set<string>()
  for (const rt of runtimes) {
    if (rt.status !== 'online') continue
    for (const cap of rt.capabilities ?? []) {
      if (cap.kind) result.add(cap.kind)
    }
  }
  return result
}

/** Harnesses with at least one ONLINE runtime whose CLI supports plugins.
 * Absent plugin_support (old daemon or old CLI) counts as unsupported —
 * conservative soft-gate. */
export function pluginSupportedHarnesses(
  runtimes: Iterable<{ status: string; capabilities?: { kind: string; plugin_support?: boolean }[] }>,
): Set<string> {
  const result = new Set<string>()
  for (const rt of runtimes) {
    if (rt.status !== 'online') continue
    for (const cap of rt.capabilities ?? []) {
      if (cap.kind && cap.plugin_support) result.add(cap.kind)
    }
  }
  return result
}

export interface CCSwitchModel {
  id: string
  name: string
}

export interface CCSwitchModelsResp {
  proxy_enabled: boolean
  models: CCSwitchModel[]
}

// AppSettings are team-wide (global): one Teams channel and one shared
// service account, editable by any authenticated member.
export interface AppSettings {
  teams_webhook_url: string

  // Jira integration (non-secret, echoed back by GET). The Jira site is
  // fixed server-side, so only the shared account email is editable here.
  jira_email: string

  // Read-only status flags from GET (tokens are never returned in plaintext).
  jira_token_set: boolean
  github_token_set: boolean
  jira_global_available: boolean
  github_global_available: boolean

  // Write-only secret inputs for PATCH. Empty token = leave unchanged;
  // clear_* = wipe a stored token.
  jira_api_token?: string
  github_token?: string
  clear_jira_token?: boolean
  clear_github_token?: boolean
}

export const api = {
  me: () => request<Me>('/api/me'),
  version: () => request<{ version: string }>('/api/version'),
  logout: () => request<void>('/auth/logout', { method: 'POST' }),
  login: (email: string, password: string) =>
    request<Me>('/auth/login', { method: 'POST', body: JSON.stringify({ email, password }) }),
  register: (email: string, password: string, name?: string) =>
    request<Me>('/auth/register', { method: 'POST', body: JSON.stringify({ email, password, name }) }),
  reset: () => request<void>('/api/reset', { method: 'POST' }),

  pairingPreview: (code: string) => request<PairingPreview>(`/api/daemon/pairing/preview?code=${encodeURIComponent(code)}`),
  pairingApprove: (code: string, runtime_name: string) =>
    request<PairingApprove>('/api/daemon/pairing/approve', {
      method: 'POST',
      body: JSON.stringify({ code, runtime_name }),
    }),

  getSettings: () => request<AppSettings>('/api/settings'),
  updateSettings: (patch: Partial<AppSettings>) =>
    request<void>('/api/settings', { method: 'PATCH', body: JSON.stringify(patch) }),

  // Personal connector store — values live on the runtime's machine (0600
  // file, proxied over the daemon WS); the server persists nothing.
  listRuntimeConnectors: (runtimeID: string) =>
    request<{ values: ConnectorValue[] }>(
      `/api/runtimes/${encodeURIComponent(runtimeID)}/connectors`,
    ),
  setRuntimeConnector: (runtimeID: string, name: string, value: string) =>
    request<void>(
      `/api/runtimes/${encodeURIComponent(runtimeID)}/connectors/${encodeURIComponent(name)}`,
      { method: 'PUT', body: JSON.stringify({ value }) },
    ),
  deleteRuntimeConnector: (runtimeID: string, name: string) =>
    request<void>(
      `/api/runtimes/${encodeURIComponent(runtimeID)}/connectors/${encodeURIComponent(name)}`,
      { method: 'DELETE' },
    ),
  // Which of these env names would an agent spawned by this runtime see
  // satisfied (connector store / claude settings.json / process env)?
  // Names only on the wire; values never leave the daemon host.
  probeRuntimeEnv: (runtimeID: string, names: string[]) =>
    request<{ results: EnvProbeResult[] }>(
      `/api/runtimes/${encodeURIComponent(runtimeID)}/env-probe`,
      { method: 'POST', body: JSON.stringify({ names }) },
    ),

  ccswitchModels: (harness?: 'claude' | 'codex') =>
    request<CCSwitchModelsResp>(
      `/api/cc-switch/models${harness === 'codex' ? '?harness=codex' : ''}`,
    ),

  listAgents: () => request<Agent[]>('/api/agents'),
  createAgent: (input: CreateAgentInput) =>
    request<{ id: string }>('/api/agents', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  updateAgent: (id: string, input: CreateAgentInput) =>
    request<{ id: string }>(`/api/agents/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(input),
    }),
  setAgentVisibility: (id: string, visibility: 'private' | 'public') =>
    request<{ id: string; visibility: 'private' | 'public' }>(
      `/api/agents/${encodeURIComponent(id)}/visibility`,
      { method: 'PATCH', body: JSON.stringify({ visibility }) },
    ),
  deleteAgent: (id: string) =>
    request<void>(`/api/agents/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  listRuntimeDir: (runtimeID: string, path: string) =>
    request<ListDirResult>(
      `/api/runtimes/${encodeURIComponent(runtimeID)}/list-dir${path ? `?path=${encodeURIComponent(path)}` : ''}`,
    ),

  createRuntimeDir: (runtimeID: string, path: string) =>
    request<{ path: string; ok: boolean }>(`/api/runtimes/${encodeURIComponent(runtimeID)}/mkdir`, {
      method: 'POST',
      body: JSON.stringify({ path }),
    }),

  // `user` widens the read scope: undefined/'me' = own tasks,
  // 'all' = every user's, '<id>' = that user's (view-only for others).
  listTasks: (user?: string) =>
    request<Task[]>(`/api/tasks${user && user !== 'me' ? `?user=${encodeURIComponent(user)}` : ''}`),
  // getTask fetches one task by id, org-wide (unscoped by reviewer). Powers the
  // ?task=<id> deep-link so a shared link opens even when the task is outside
  // the caller's review queue.
  getTask: (id: string) => request<Task>(`/api/tasks/${encodeURIComponent(id)}`),
  listTeamMembers: () => request<TeamMember[]>('/api/team/members'),
  listTeamRuntimes: () => request<TeamRuntime[]>('/api/team/runtimes'),
  createTask: (input: CreateTaskInput) =>
    request<{ id: string }>('/api/tasks', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  startTask: (id: string, agent_id?: string) =>
    request<{ status: string }>(`/api/tasks/${encodeURIComponent(id)}/start`, {
      method: 'POST',
      body: JSON.stringify({ agent_id: agent_id || '' }),
    }),
  chatTask: (id: string, content: string) =>
    request<{ status: string }>(`/api/tasks/${encodeURIComponent(id)}/chat`, {
      method: 'POST',
      body: JSON.stringify({ content }),
    }),
  // Stage files for the task's next dispatch (start/chat/retry drains the
  // queue into the daemon, which writes them into the task workspace).
  uploadTaskAttachments: (id: string, files: File[]) => {
    const fd = new FormData()
    for (const f of files) fd.append('files', f, f.name)
    return request<{ attachments: AttachmentMeta[] }>(
      `/api/tasks/${encodeURIComponent(id)}/attachments`,
      { method: 'POST', body: fd },
    )
  },
  cancelTask: (id: string) =>
    request<void>(`/api/tasks/${encodeURIComponent(id)}/cancel`, { method: 'POST' }),
  retryTask: (id: string) =>
    request<{ status: string }>(`/api/tasks/${encodeURIComponent(id)}/retry`, { method: 'POST' }),
  completeTask: (id: string) =>
    request<void>(`/api/tasks/${encodeURIComponent(id)}/complete`, { method: 'POST' }),
  completeTasks: (ids: string[]) =>
    request<{ completed: number; failed: number; results: { id: string; ok: boolean; error?: string }[] }>(
      '/api/tasks/complete',
      { method: 'POST', body: JSON.stringify({ ids }) },
    ),
  archiveTask: (id: string) =>
    request<void>(`/api/tasks/${encodeURIComponent(id)}/archive`, { method: 'POST' }),
  archiveTasks: (ids: string[]) =>
    request<{ archived: number; failed: number; results: { id: string; ok: boolean; error?: string }[] }>(
      '/api/tasks/archive',
      { method: 'POST', body: JSON.stringify({ ids }) },
    ),
  listArchivedTasks: () => request<ArchivedTask[]>('/api/tasks/archived'),
  deleteTask: (id: string) =>
    request<void>(`/api/tasks/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  deleteTasks: (ids: string[]) =>
    request<{ deleted: number; failed: number; results: { id: string; ok: boolean; error?: string }[] }>(
      '/api/tasks/delete',
      { method: 'POST', body: JSON.stringify({ ids }) },
    ),
  taskMessages: (id: string) => request<TaskMessage[]>(`/api/tasks/${encodeURIComponent(id)}/messages`),

  // resolveTaskFile asks the daemon to resolve a path reference (as printed in
  // the transcript) to a real file under the task workspace — literal path
  // first, then a tree walk. Used by the "open in VS Code" deep-link.
  resolveTaskFile: (taskId: string, ref: string) =>
    request<{ path?: string; found: boolean }>(
      `/api/tasks/${encodeURIComponent(taskId)}/resolve-file?ref=${encodeURIComponent(ref)}`,
    ),

  discoverCapabilities: (runtimeID: string, workspace?: string) => {
    const q = new URLSearchParams()
    if (workspace) q.set('workspace', workspace)
    const qs = q.toString()
    return request<DiscoveryResult>(
      `/api/runtimes/${encodeURIComponent(runtimeID)}/capabilities${qs ? `?${qs}` : ''}`,
    )
  },

  listMarketplacePlugins: (runtimeID: string, refresh: boolean) => {
    const q = new URLSearchParams()
    if (refresh) q.set('refresh', '1')
    const qs = q.toString()
    return request<MarketplaceData>(
      `/api/runtimes/${encodeURIComponent(runtimeID)}/marketplace/plugins${qs ? `?${qs}` : ''}`,
    )
  },

  installMarketplacePlugin: (
    runtimeID: string,
    body: { pluginId: string; scope?: 'user' | 'project' | 'local'; workspacePath?: string },
  ) =>
    request<InstallResult>(`/api/runtimes/${encodeURIComponent(runtimeID)}/marketplace/install`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  listWatchers: () => request<Watcher[]>('/api/watchers'),
  listWatcherSources: () => request<string[]>('/api/watchers/sources'),
  createWatcher: (input: CreateWatcherInput) =>
    request<{ id: string }>('/api/watchers', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  updateWatcher: (id: string, patch: UpdateWatcherInput) =>
    request<void>(`/api/watchers/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify(patch),
    }),
  deleteWatcher: (id: string) =>
    request<void>(`/api/watchers/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  runWatcherNow: (id: string) =>
    request<void>(`/api/watchers/${encodeURIComponent(id)}/run`, { method: 'POST' }),

  listMarketplaceSources: () => request<MarketplaceSource[]>('/api/marketplace/sources'),
  createMarketplaceSource: (input: CreateMarketplaceSourceInput) =>
    request<{ id: string }>('/api/marketplace/sources', {
      method: 'POST',
      body: JSON.stringify(input),
    }),
  deleteMarketplaceSource: (id: string) =>
    request<void>(`/api/marketplace/sources/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  syncMarketplaceSource: (id: string) =>
    request<{ sync_status: string; local_path?: string }>(
      `/api/marketplace/sources/${encodeURIComponent(id)}/sync`,
      { method: 'POST' },
    ),
  listSourcePlugins: (id: string) =>
    request<MarketplaceSourcePlugin[]>(`/api/marketplace/sources/${encodeURIComponent(id)}/plugins`),

  // --- chat mode (conversations) ---
  // archived=true returns archived threads instead of active ones.
  listConversations: (archived?: boolean) =>
    request<Conversation[]>(`/api/conversations${archived ? '?archived=1' : ''}`),
  createConversation: (input: { title?: string; workspace_path: string }) =>
    request<{ id: string }>('/api/conversations', { method: 'POST', body: JSON.stringify(input) }),
  getConversation: (id: string) =>
    request<ConversationDetail>(`/api/conversations/${encodeURIComponent(id)}`),
  sendConversationMessage: (id: string, content: string, target_agent_ids: string[]) =>
    request<{ status: string; message_id: string }>(
      `/api/conversations/${encodeURIComponent(id)}/message`,
      { method: 'POST', body: JSON.stringify({ content, target_agent_ids }) },
    ),
  // Stage files for the conversation's next message; the batch dispatch drains
  // the queue and the daemon writes them into the shared workspace.
  uploadConversationAttachments: (id: string, files: File[]) => {
    const fd = new FormData()
    for (const f of files) fd.append('files', f, f.name)
    return request<{ attachments: AttachmentMeta[] }>(
      `/api/conversations/${encodeURIComponent(id)}/attachments`,
      { method: 'POST', body: fd },
    )
  },
  // No agentID stops the whole conversation (batch + follow-up queue); with an
  // agentID only that agent's in-flight turn is killed and its planned future
  // stages dropped — the rest of the batch keeps running.
  cancelConversation: (id: string, agentID?: string) =>
    request<{ status: string }>(`/api/conversations/${encodeURIComponent(id)}/cancel`, {
      method: 'POST',
      body: JSON.stringify(agentID ? { agent_id: agentID } : {}),
    }),
  archiveConversation: (id: string) =>
    request<{ status: string }>(`/api/conversations/${encodeURIComponent(id)}/archive`, { method: 'POST' }),
  // Per-agent session reports cached when the conversation was archived. Each
  // entry opens via openConversationReport(id, session_id, …).
  conversationReports: (id: string) =>
    request<ConversationReport[]>(`/api/conversations/${encodeURIComponent(id)}/reports`),
  deleteConversation: (id: string) =>
    request<{ status: string }>(`/api/conversations/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  // Opens the OS-native folder picker (desktop build). available=false when no
  // native picker is wired (headless/browser) → caller falls back to the
  // in-app directory browser. path="" means the user cancelled.
  pickDirectory: () =>
    request<{ available: boolean; path?: string }>('/api/native/pick-directory', { method: 'POST' }),
  // Open an external URL with the OS default handler (desktop build). The
  // server validates the scheme (http/https/vscode) before shelling out.
  openURL: (url: string) =>
    request<{ available: boolean }>('/api/native/open-url', {
      method: 'POST',
      body: JSON.stringify({ url }),
    }),
}

// Chat mode. A conversation is a free-form, multi-agent thread (see the Go
// `conversations` table). Token/cost fields mirror Task so the UI can show
// cumulative spend.
export interface Conversation {
  id: string
  title: string
  workspace_path: string
  created_at: string
  last_active_at: string
  input_tokens: number
  output_tokens: number
  cache_creation_input_tokens: number
  cache_read_input_tokens: number
  cost_usd: number
  run_duration_ms: number
  // Set (RFC3339) once the thread is archived; empty/undefined = active.
  archived_at?: string
  // True while a batch is in flight (from the list endpoint's snapshot at
  // fetch time; live flips come from the WS conversation event stream).
  running?: boolean
  // True on an archived thread when at least one agent session JSONL was cached
  // (listed via GET /api/conversations/{id}/reports).
  has_report?: boolean
  // Sticky routing target: the agent id set a no-mention message routes to
  // (last-addressed agents). Written back by the server on every send; the
  // composer chip mirrors it.
  target_agent_ids?: string[]
}
// One cached per-agent session report of an archived conversation.
export interface ConversationReport {
  session_id: string
  agent_id?: string
  agent_name: string
}

export interface ConversationMessage {
  id: string
  role: 'user' | 'agent' | 'system'
  kind?: string
  name?: string
  content?: string
  meta?: string
  // target_agent_id: who the user @-addressed (set on user rows).
  // author_agent_id: which agent produced an agent row — lets one thread show
  // replies attributed to several agents.
  target_agent_id?: string
  author_agent_id?: string
  // The turn this row belongs to (RunConversationTurn.TurnID). Groups a
  // turn's rows so the transcript splits back-to-back turns of the same
  // agent. Empty on rows persisted before the column existed.
  turn_id?: string
  created_at: string
}

export interface ConversationDetail extends Omit<Conversation,
  'input_tokens' | 'output_tokens' | 'cache_creation_input_tokens' | 'cache_read_input_tokens' | 'cost_usd' | 'run_duration_ms'> {
  messages: ConversationMessage[]
  // Snapshot of the in-flight batch at load time, so a client that opens the
  // thread mid-run shows "working" immediately (streamed events can be minutes
  // apart during a long tool call). running_agent_ids lists agents with a
  // currently-running turn; the raw agent shows as "".
  running?: boolean
  running_agent_ids?: string[]
  // User messages still sitting in the follow-up queue (sent mid-batch, not
  // yet dispatched). The transcript renders them as "waiting" below the live
  // turns instead of as settled history.
  queued_message_ids?: string[]
}

export interface CapabilitySkill {
  name: string
  description: string
}
export interface CapabilityMCP {
  name: string
  type: string
  url?: string
  source?: string
}
export interface CapabilityEnvReq {
  name: string
  description?: string
  type?: 'secret' | 'string'
  optional?: boolean
  aliases?: string[]
  helpUrl?: string
}
export interface CapabilityBinReq {
  name: string
  installHint?: string
  optional?: boolean
}
export interface CapabilityRequires {
  services?: string[]
  env?: CapabilityEnvReq[]
  bins?: CapabilityBinReq[]
}
export interface CapabilityEnvCheck {
  name: string
  declared: boolean
  optional?: boolean
  satisfied: boolean
  source?: string
  via?: string
}
export interface CapabilityBinCheck {
  name: string
  declared: boolean
  optional?: boolean
  found: boolean
  path?: string
  installHint?: string
}
export interface CapabilityPreflight {
  env?: CapabilityEnvCheck[]
  bins?: CapabilityBinCheck[]
  ready: boolean
}
export interface CapabilityPlugin {
  key?: string
  name: string
  scope: string
  enabled?: boolean
  version?: string
  installPath?: string
  skillCount: number
  mcpCount: number
  skills: CapabilitySkill[]
  mcps: CapabilityMCP[]
  requires?: CapabilityRequires
  preflight?: CapabilityPreflight
}
// One stored personal connector entry on a runtime — presence means set;
// values never leave the daemon host.
export interface ConnectorValue {
  name: string
  updated_at?: string
}
// One env-probe outcome: would a spawn on the runtime see this variable, and
// from which source ("connectors" | "claude-settings" | "process-env").
export interface EnvProbeResult {
  name: string
  satisfied: boolean
  source?: string
}
export interface CapabilityScope {
  plugins: CapabilityPlugin[]
  skills: CapabilitySkill[]
  mcps: CapabilityMCP[]
}
export interface DiscoveryResult {
  global: CapabilityScope
  project: CapabilityScope
  workspace?: string
}

export interface MarketplaceInstall {
  scope: 'user' | 'project' | string
  projectPath?: string
}
export interface MarketplacePlugin {
  pluginId: string
  name: string
  description: string
  marketplaceName: string
  installed: boolean
  version?: string
  skills: string[]
  installedScopes: MarketplaceInstall[]
}
export interface MarketplaceEntry {
  name: string
  label?: string        // user-typed alias; falls back to name when absent
  type: string
  location: string
  lastUpdated?: string
}
export interface MarketplaceData {
  available: MarketplacePlugin[]
  installed: unknown
  marketplaces: MarketplaceEntry[]
}

export interface InstallResult {
  ok: boolean
  command?: string
  stdout?: string
  stderr?: string
  error?: string
}

export type TaskPriority = 'high' | 'medium' | 'low' | 'p1' | 'p2' | 'p3' | 'p4'

export interface Task {
  id: string
  title: string
  description?: string
  status: 'todo' | 'running' | 'review' | 'done' | 'failed'
  priority?: TaskPriority
  assigned_agent_id?: string
  started_at?: string
  finished_at?: string
  conclusion?: string
  // Per-task workspace the daemon prepared (used for the VS Code deep-link).
  workspace_path?: string
  created_at: string
  updated_at: string
  archived_at?: string
  // Cumulative token usage and cost across all runs/chats of this task,
  // summed from each turn's result event. cost_usd is 0 for
  // subscription/OAuth runs where the CLI reports no dollar cost.
  input_tokens?: number
  output_tokens?: number
  cache_creation_input_tokens?: number
  cache_read_input_tokens?: number
  cost_usd?: number
  // Set when imported from an upstream tracker (e.g. Jira). external_url
  // is server-computed (browser doesn't know the Atlassian domain).
  external_source?: string
  external_key?: string
  external_url?: string
  // Creator (provenance only) from the list endpoint.
  user_id?: string
  user_email?: string
  user_name?: string
  // Reviewer: the member whose runtime runs the task and the only one who can
  // act on it. A task belongs to its reviewer; editability is reviewer_id ===
  // session user (falling back to user_id when unset).
  reviewer_id?: string
  reviewer_email?: string
  reviewer_name?: string
}

// TeamMember is a directory row for the board's member filter.
export interface TeamMember {
  id: string
  email: string
  name?: string
}

// TeamRuntime is a read-only view of another member's runtime (with its
// owner's identity). Returned by /api/team/runtimes; no action affordances —
// you can see whether a teammate's runtime is online but not operate it.
export interface TeamRuntime {
  runtime_id: string
  name: string
  hostname?: string
  os?: string
  arch?: string
  status: 'online' | 'offline'
  last_seen_at?: string
  capabilities?: { kind: string; version?: string }[]
  owner_id: string
  owner_name?: string
  owner_email: string
}

// ArchivedTask is the row shape returned by /api/tasks/archived. It's a
// Task with `archived_at` always present and a `has_report` flag — the
// flag is false for Codex tasks (no session JSONL) and for archives
// whose .jsonl file has been removed.
export interface ArchivedTask extends Task {
  archived_at: string
  has_report: boolean
}

export interface CreateTaskInput {
  title: string
  description?: string
  priority?: TaskPriority | ''
  assigned_agent_id?: string
  // The member whose runtime runs the task and who reviews it. Defaults to the
  // creator (self-review) when omitted.
  reviewer_id?: string
  // Create the task held in To Do: even with an agent assigned it won't run
  // until started manually. Defaults to false (assign an agent → it runs).
  to_todo?: boolean
}

export interface TaskMessage {
  id: string
  task_id: string
  role: 'user' | 'agent' | 'system'
  kind?: string
  name?: string
  content?: string
  meta?: unknown
  created_at: string
}

export interface AttachmentMeta {
  id: string
  name: string
  size: number
}

export interface Watcher {
  id: string
  name: string
  source: string
  query: string
  interval_sec: number
  agent_id?: string
  title_tmpl: string
  prompt_tmpl: string
  auto_start: boolean
  enabled: boolean
  cursor?: string
  last_run_at?: string
  last_error?: string
  created_at: string
  updated_at: string
  reviewer_id?: string
}

export interface CreateWatcherInput {
  name: string
  source: string
  query: string
  interval_sec?: number
  agent_id?: string
  title_tmpl?: string
  prompt_tmpl?: string
  auto_start?: boolean
  reviewer_id?: string
}

export type UpdateWatcherInput = Partial<{
  name: string
  query: string
  interval_sec: number
  agent_id: string
  title_tmpl: string
  prompt_tmpl: string
  auto_start: boolean
  enabled: boolean
  reviewer_id: string
}>

export interface MarketplaceSource {
  id: string
  name: string
  type: 'plugin'
  git_url: string
  branch: string
  last_synced_at?: string
  sync_status: 'pending' | 'syncing' | 'synced' | 'error'
  sync_error?: string
  local_path?: string
  created_at: string
}

export interface CreateMarketplaceSourceInput {
  type: 'plugin'
  git_url: string
  branch?: string
}

export interface MarketplaceSourcePlugin {
  id?: string
  name: string
  description?: string
  version?: string
  transport?: string
  command?: string
  args?: string[]
  env?: string[]
  // Raw marketplace.json capability lists: entries are either relative
  // paths ("./skills/foo") or objects with a name field.
  skills?: unknown
  commands?: unknown
  agents?: unknown
  // Dependency contract, enriched server-side at sync time from the plugin's
  // plugin.json (requires) and .mcp.json placeholder scan (detected*).
  requires?: CapabilityRequires
  detectedEnv?: string[]
  detectedBins?: string[]
}
