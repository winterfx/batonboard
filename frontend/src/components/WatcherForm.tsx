import { useMemo, useState } from 'react'
import { toast } from 'sonner'
import { ChevronLeft } from 'lucide-react'
import {
  api, type Agent, type Watcher, type CreateWatcherInput, type UpdateWatcherInput,
} from '../api/client'
import { DialogFooter } from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Label } from '@/components/ui/label'
import {
  Select, SelectTrigger, SelectValue, SelectContent, SelectItem,
} from '@/components/ui/select'
import { MemberSelect } from './MemberSelect'

interface Props {
  sources: string[]
  agents: Agent[]
  editing: Watcher | null
  showBack?: boolean
  onCancel?: () => void
  onSaved: () => void
}

// WatcherForm is the slimmed-down create/edit surface used by both
// CreateTaskDialog (Auto-import tab) and WatchersDialog (edit). The
// shape on screen is:
//
//   Source        ▾
//   ─ source-specific:
//       GitHub:   Git URL  (parsed → base_url + org)
//       Jira:     JQL textarea
//   Agent          ▾
//   ☐ Start tasks immediately
//   ▸ Advanced (name, interval)
//
// Templates are not surfaced — server fills per-source defaults on
// create and we never re-send them on edit, so user-supplied SQL
// overrides survive untouched.
export function WatcherForm({
  sources, agents, editing, showBack = false, onCancel, onSaved,
}: Props) {
  const init = useMemo(() => initialForm(editing, sources), [editing, sources])
  const [source, setSource] = useState(init.source)
  const [gitURL, setGitURL] = useState(init.gitURL)
  const [ghEvent, setGhEvent] = useState(init.ghEvent)
  const [jiraJQL, setJiraJQL] = useState(init.jiraJQL)
  const [agentID, setAgentID] = useState(init.agentID)
  const [intervalMin, setIntervalMin] = useState(init.intervalMin)
  const [reviewerID, setReviewerID] = useState(init.reviewerID)
  const [submitting, setSubmitting] = useState(false)

  // Name is never user-facing — derived from source-specific input on
  // create, preserved verbatim on edit. The user shouldn't have to
  // invent a label for what is essentially an auto-running query.
  const autoName = useMemo(() => deriveAutoName(source, gitURL, jiraJQL, ghEvent), [source, gitURL, jiraJQL, ghEvent])

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()

    let query: string
    if (source === 'github') {
      const parsed = parseGitOrgURL(gitURL)
      if (!parsed) {
        toast.error('Need at least host + org, e.g. github.example.com/example-org')
        return
      }
      query = JSON.stringify({ ...parsed, event: ghEvent })
    } else if (source === 'jira') {
      if (!jiraJQL.trim()) { toast.error('JQL required'); return }
      query = jiraJQL.trim()
    } else {
      toast.error('pick a source')
      return
    }

    // Name: editing preserves the existing label; new uses the
    // auto-derived one (computed from source + query inputs). The
    // form never asks the user for a name.
    const finalName = editing ? editing.name : autoName
    if (!finalName) { toast.error('fill in URL or JQL first'); return }
    const intervalSec = Math.max(60, intervalMin * 60)

    setSubmitting(true)
    try {
      if (editing) {
        const patch: UpdateWatcherInput = {
          name: finalName,
          query,
          interval_sec: intervalSec,
          agent_id: agentID,
          auto_start: true,
          reviewer_id: reviewerID,
        }
        await api.updateWatcher(editing.id, patch)
        toast.success('updated')
      } else {
        const input: CreateWatcherInput = {
          name: finalName,
          source,
          query,
          interval_sec: intervalSec,
          agent_id: agentID || undefined,
          auto_start: true,
          reviewer_id: reviewerID || undefined,
        }
        await api.createWatcher(input)
        toast.success('created')
      }
      onSaved()
    } catch (err) {
      toast.error((err as Error)?.message || 'save failed')
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <form onSubmit={submit} className="flex max-h-[65vh] flex-col gap-4 overflow-y-auto overflow-x-hidden px-0.5">
      <Field label="Source">
        <Select value={source} onValueChange={(v) => setSource(v ?? '')} disabled={!!editing}>
          <SelectTrigger className="w-full">
            <SelectValue>{(v) => sourceLabel(typeof v === 'string' ? v : source)}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            {sources.map((s) => (
              <SelectItem key={s} value={s}>{sourceLabel(s)}</SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>

      {source === 'github' && (
        <>
          <Field label="Git URL" hint="paste the org page URL — both host and org get parsed out">
            <Input
              value={gitURL}
              onChange={(e) => setGitURL(e.target.value)}
              placeholder="https://github.example.com/example-org"
            />
          </Field>
          <Field label="Event" hint="which PRs in the org to watch for">
            <Select value={ghEvent} onValueChange={(v) => setGhEvent(v || GH_EVENT_DEFAULT)}>
              <SelectTrigger className="w-full">
                <SelectValue>{(v) => ghEventLabel(typeof v === 'string' ? v : ghEvent)}</SelectValue>
              </SelectTrigger>
              <SelectContent>
                {GH_EVENTS.map((e) => (
                  <SelectItem key={e.value} value={e.value}>{e.label}</SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
        </>
      )}

      {source === 'jira' && (
        <Field label="JQL" hint="raw Jira Query Language — runs as the user from ATLASSIAN_EMAIL env">
          <Textarea
            value={jiraJQL}
            onChange={(e) => setJiraJQL(e.target.value)}
            rows={3}
            placeholder="assignee = currentUser() AND statusCategory != Done"
            className="font-mono text-xs"
          />
        </Field>
      )}

      <div className="grid grid-cols-[1fr_auto] gap-3">
        <Field label="Agent">
          <Select value={agentID || '__none'} onValueChange={(v) => setAgentID(!v || v === '__none' ? '' : v)}>
            <SelectTrigger className="w-full">
              <SelectValue>
                {(v) => agentValueLabel(typeof v === 'string' ? v : agentID, agents)}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="__none">unassigned</SelectItem>
              {agents.map((a) => <SelectItem key={a.id} value={a.id}>{a.name}</SelectItem>)}
            </SelectContent>
          </Select>
        </Field>
        <Field label="Poll every (min)">
          <Input
            type="number" min={1} className="w-24"
            value={intervalMin}
            onChange={(e) => setIntervalMin(Math.max(1, Number(e.target.value) || 5))}
          />
        </Field>
      </div>

      <Field label="Reviewer" hint="who runs imported tasks — pick a member, or Auto to route by the ticket's Jira assignee">
        <MemberSelect value={reviewerID} onChange={setReviewerID} allowNone />
      </Field>

      <DialogFooter>
        {onCancel && (showBack ? (
          <Button type="button" variant="ghost" onClick={onCancel} disabled={submitting} className="gap-1">
            <ChevronLeft className="size-3.5" /> Back
          </Button>
        ) : (
          <Button type="button" variant="secondary" onClick={onCancel} disabled={submitting}>
            Cancel
          </Button>
        ))}
        <Button type="submit" disabled={submitting}>
          {submitting ? 'Saving…' : editing ? 'Save changes' : 'Create'}
        </Button>
      </DialogFooter>
    </form>
  )
}

function Field({
  label, hint, children,
}: {
  label: string
  hint?: string
  children: React.ReactNode
}) {
  return (
    <div className="flex flex-col gap-1">
      <Label className="text-xs font-bold">{label}</Label>
      {children}
      {hint && <p className="text-[10px] text-muted-foreground">{hint}</p>}
    </div>
  )
}

function agentValueLabel(value: string, agents: Agent[]): string {
  if (!value || value === '__none') return 'unassigned'
  return agents.find((a) => a.id === value)?.name ?? value
}

// GitHub watcher event types. Mirrors backend ghEventQualifier — values
// are stored verbatim in the watcher query JSON's `event` field.
const GH_EVENT_DEFAULT = 'review_requested'
const GH_EVENTS = [
  { value: 'review_requested', label: "Requested reviewer" },
  { value: 'authored', label: 'Authored by you' },
] as const

function ghEventLabel(v: string): string {
  return GH_EVENTS.find((e) => e.value === v)?.label ?? GH_EVENTS[0].label
}

function sourceLabel(s: string): string {
  switch (s) {
    case 'github': return 'GitHub'
    case 'jira':   return 'Jira'
    default:       return s
  }
}

// parseGitOrgURL extracts {base_url, org} from whatever the user pasted.
// Tolerant on purpose:
//   - missing scheme → assume https://
//   - extra path segments after the org (e.g. /pulls) → discarded, the
//     adapter only cares about org-level scope today
//   - trailing slashes / case variations on the host → preserved as-is
// Returns null only when there's no host or no first path segment.
function parseGitOrgURL(raw: string): { base_url: string; org: string } | null {
  let s = raw.trim()
  if (!s) return null
  if (!/^https?:\/\//i.test(s)) s = 'https://' + s
  let u: URL
  try { u = new URL(s) } catch { return null }
  if (!u.host) return null
  const segments = u.pathname.split('/').filter(Boolean)
  if (segments.length === 0) return null
  return { base_url: `${u.protocol}//${u.host}`, org: segments[0] }
}

function deriveAutoName(source: string, gitURL: string, jql: string, ghEvent: string): string {
  if (source === 'github') {
    const parsed = parseGitOrgURL(gitURL)
    if (!parsed) return ''
    const tag = ghEvent === 'authored' ? 'authored' : 'review'
    return `GH ${tag} · ${parsed.org}`
  }
  if (source === 'jira') {
    const t = jql.trim()
    if (!t) return ''
    return `Jira · ${t.length > 30 ? t.slice(0, 30) + '…' : t}`
  }
  return ''
}

interface InitialForm {
  source: string
  gitURL: string
  ghEvent: string
  jiraJQL: string
  agentID: string
  intervalMin: number
  reviewerID: string
}

function initialForm(editing: Watcher | null, sources: string[]): InitialForm {
  if (!editing) {
    return {
      source: sources.includes('github') ? 'github' : (sources[0] || 'github'),
      gitURL: '',
      ghEvent: GH_EVENT_DEFAULT,
      jiraJQL: '',
      agentID: '',
      intervalMin: 5,
      reviewerID: '',
    }
  }
  const base: InitialForm = {
    source: editing.source,
    gitURL: '',
    ghEvent: GH_EVENT_DEFAULT,
    jiraJQL: '',
    agentID: editing.agent_id || '',
    intervalMin: Math.max(1, Math.round(editing.interval_sec / 60)),
    reviewerID: editing.reviewer_id ?? '',
  }
  if (editing.source === 'github') {
    try {
      const parsed = JSON.parse(editing.query) as { base_url?: string; org?: string; event?: string }
      if (parsed.base_url && parsed.org) {
        base.gitURL = `${parsed.base_url.replace(/\/$/, '')}/${parsed.org}`
      }
      // Pre-field watchers have no event — fall back to the default so the
      // dropdown shows the behaviour they were already running.
      if (parsed.event && GH_EVENTS.some((e) => e.value === parsed.event)) {
        base.ghEvent = parsed.event
      }
    } catch { /* malformed — show empty, user re-enters */ }
  } else if (editing.source === 'jira') {
    base.jiraJQL = editing.query
  }
  return base
}
