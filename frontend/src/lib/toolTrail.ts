// toolTrail — a read-only classifier that turns the tool calls we already
// persist (messages.kind="tool_use", carrying name + meta.input) into a
// coarse, skill-agnostic "trail" of meaningful actions.
//
// The premise (see design discussion): a task's real progress isn't a fixed
// pipeline of phases — it's the sequence of side-effecting / external tool
// calls it makes. Pulling a Jira issue, editing files, running tests, opening
// a PR — those are the milestones. Read/Grep/Glob/thinking are mechanics and
// get folded away. This derives all of that from the tool *name* (MCP tools
// are literally prefixed `mcp__`) plus a light parse of Bash command heads.
// No protocol or collection changes — purely the read path.

export type ToolTier = 'external' | 'skill' | 'mutate' | 'command' | 'subagent' | 'local'

export interface ToolClass {
  tier: ToolTier
  // milestone=true surfaces it as its own row in the trail; false folds it
  // into the "N local steps" marker.
  milestone: boolean
  label: string // human-readable action, e.g. "Opened PR", "Edited file"
  detail?: string // file path / jira key / command head — secondary text
}

function asRecord(v: unknown): Record<string, unknown> {
  return v && typeof v === 'object' ? (v as Record<string, unknown>) : {}
}

// The daemon wraps the tool's arguments under meta.input (Claude) or carries
// meta.command / meta.query (Codex). Normalize to a single object/string.
// Persisted conversation rows pass the meta DB column through as a raw JSON
// *string* while live WS events carry an object — accept both.
function getInput(meta: unknown): Record<string, unknown> {
  if (typeof meta === 'string' && meta) {
    try { meta = JSON.parse(meta) } catch { return {} }
  }
  const m = asRecord(meta)
  if (m.input !== undefined) return asRecord(m.input)
  if (typeof m.command === 'string') return { command: m.command }
  if (typeof m.query === 'string') return { query: m.query }
  return m
}

function str(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

function basename(p: string): string {
  if (!p) return ''
  const parts = p.split('/').filter(Boolean)
  return parts[parts.length - 1] || p
}

function firstLine(s: string): string {
  const line = s.split('\n')[0]?.trim() ?? ''
  return line.length > 80 ? line.slice(0, 79) + '…' : line
}

// Skill/MCP bash wrappers often prefix the real command with a stack of
// `VAR=value` env assignments and a `cd x &&`. Strip those so both the
// displayed detail AND the classification key off the real command (otherwise
// `cd … && git clone` reads as a no-op `cd`).
function stripBashPrefix(cmd: string): string {
  let s = cmd.trim()
  s = s.replace(/^((?:[A-Za-z_][A-Za-z0-9_]*=(?:"[^"]*"|'[^']*'|\S+)\s+)+)/, '')
  s = s.replace(/^cd\s+(?:"[^"]*"|'[^']*'|\S+)\s*&&\s*/, '')
  return s || cmd
}

// "getJiraIssue" / "createConfluencePage" -> "Get Jira Issue" …
function humanizeCamel(s: string): string {
  return s
    .replace(/[_-]+/g, ' ')
    .replace(/([a-z\d])([A-Z])/g, '$1 $2')
    .replace(/\s+/g, ' ')
    .trim()
    .replace(/^\w/, (c) => c.toUpperCase())
}

// mcp__claude_ai_Atlassian_Rovo__getJiraIssue -> "Atlassian Rovo"
function prettyServer(raw: string): string {
  return raw
    .replace(/^claude_ai_/, '')
    .replace(/_/g, ' ')
    .trim()
}

const ext = (label: string, detail?: string): ToolClass => ({ tier: 'external', milestone: true, label, detail })

// Bash is native but can reach outside the workspace. We can't know intent, so
// match a small set of high-value command heads; everything trivial folds away.
function classifyBash(cmd: string): ToolClass {
  const c = stripBashPrefix(cmd)
  const detail = firstLine(c)
  const h = ' ' + c.toLowerCase().replace(/\s+/g, ' ') + ' '

  // External / real-world side effects
  if (/ gh (pr|api) /.test(h)) return ext('GitHub PR', detail)
  if (/ gh issue /.test(h)) return ext('GitHub issue', detail)
  if (/ git push /.test(h)) return ext('Pushed commits', detail)
  if (/ (kubectl|terraform apply|gcloud |aws |docker push|helm ) /.test(h)) return ext('Deploy / infra', detail)
  if (/ (npm|pnpm|yarn) publish | twine upload /.test(h)) return ext('Published package', detail)
  if (/ (curl|wget|http|https) /.test(h) && /( -x ?(post|put|delete)| --data| -d )/.test(h)) return ext('HTTP request', detail)

  // Meaningful local commands (kept, but not "external")
  if (/ git commit /.test(h)) return { tier: 'command', milestone: true, label: 'Committed', detail }
  if (/ (pytest|go test|jest|vitest|cargo test|npm test|mvn test) /.test(h) || / -m pytest /.test(h)) return { tier: 'command', milestone: true, label: 'Ran tests', detail }
  if (/ (go build|tsc|make |cargo build|gradle|mvn package|vite build|npm run build) /.test(h)) return { tier: 'command', milestone: true, label: 'Built', detail }
  if (/ (npm|pnpm|yarn|pip|pip3|go get|cargo add) (install|add|i|get) /.test(h)) return { tier: 'command', milestone: true, label: 'Installed deps', detail }

  // Pure inspection noise — fold away
  if (/^(ls|cat|pwd|cd|echo|head|tail|find|grep|rg|wc|which|env|export|sed|awk|sort|uniq|tree|stat|file|date|whoami)\b/.test(c)) {
    return { tier: 'local', milestone: false, label: 'shell', detail }
  }

  // Unknown command — keep it visible but low-key
  return { tier: 'command', milestone: true, label: 'Ran command', detail }
}

export function classifyTool(name: string | undefined, meta: unknown): ToolClass {
  const n = (name || '').trim()
  const input = getInput(meta)

  // MCP tools are the clearest "external" signal — the name encodes server +
  // action: mcp__<server>__<tool>.
  if (n.startsWith('mcp__')) {
    const parts = n.split('__')
    const server = prettyServer(parts[1] || '')
    const tool = parts.slice(2).join(' ') || 'call'
    const label = humanizeCamel(tool)
    return { tier: 'external', milestone: true, label, detail: server || undefined }
  }

  switch (n) {
    case 'Write':
      return { tier: 'mutate', milestone: true, label: 'Wrote file', detail: basename(str(input.file_path)) }
    case 'Edit':
    case 'MultiEdit':
    case 'NotebookEdit':
      return { tier: 'mutate', milestone: true, label: 'Edited file', detail: basename(str(input.file_path)) }
    case 'Task':
    case 'Agent': // newer CLIs renamed Task → Agent; same shape
      return { tier: 'subagent', milestone: true, label: 'Spawned subagent', detail: firstLine(str(input.description)) || str(input.subagent_type) }
    case 'WebSearch':
      return ext('Web search', firstLine(str(input.query)))
    case 'WebFetch':
      return ext('Fetched URL', str(input.url))
    case 'Bash':
      return classifyBash(str(input.command))
    // Codex app-server items, normalized by the daemon: "command" carries
    // meta.command (classified exactly like a claude Bash call, so both
    // harnesses' traces read the same) and "file_change" carries
    // meta.locations — the affected file paths.
    case 'command':
      return classifyBash(str(input.command))
    case 'file_change': {
      const locs = Array.isArray(input.locations)
        ? input.locations.filter((p): p is string => typeof p === 'string')
        : []
      const detail = locs.length > 1
        ? `${basename(locs[0])} +${locs.length - 1}`
        : basename(locs[0] ?? '')
      return { tier: 'mutate', milestone: true, label: 'Edited file', detail }
    }
    case 'Skill': {
      // The Skill tool carries { skill, args } — surface which skill ran.
      const skill = str(input.skill)
      const args = str(input.args)
      return { tier: 'skill', milestone: true, label: 'Skill', detail: skill ? (args ? `${skill} ${args}` : skill) : undefined }
    }
    // Local mechanics fold out of the trail (milestone=false), but expanded
    // traces still render them — carry the target so the row reads
    // "Read go.mod" instead of a bare "Read".
    case 'Read':
    case 'NotebookRead':
      return { tier: 'local', milestone: false, label: n, detail: basename(str(input.file_path) || str(input.notebook_path)) }
    case 'Grep':
      return { tier: 'local', milestone: false, label: n, detail: firstLine(str(input.pattern)) }
    case 'Glob':
      return { tier: 'local', milestone: false, label: n, detail: str(input.pattern) }
    case 'LS':
      return { tier: 'local', milestone: false, label: n, detail: basename(str(input.path)) }
    case 'TodoWrite':
    case 'ToolSearch': // mechanical: loading tool schemas — noise, fold away
      return { tier: 'local', milestone: false, label: n, detail: '' }
    default:
      // Unknown / future tools: keep visible rather than silently dropping.
      return { tier: n ? 'command' : 'local', milestone: !!n, label: n || 'tool', detail: '' }
  }
}
