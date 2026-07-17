import { useEffect, useMemo, useRef, useState } from 'react'
import { X, Send, Check, Trash2, Archive, ExternalLink, RotateCw, Code, Coins, ArrowDown, Paperclip } from 'lucide-react'
import { toast } from 'sonner'
import { api, ApiError, type Agent, type Task, type TaskMessage } from '../api/client'
import type { TaskEvent } from '../hooks/useDashboardWS'
import { Markdown } from './Markdown'
import { PriorityIcon } from './PriorityIcon'
import { ToolFold, formatTokens } from './transcript'
import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'
import {
  Select, SelectTrigger, SelectValue, SelectContent, SelectItem,
} from '@/components/ui/select'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogFooter,
} from '@/components/ui/dialog'
import { STATUS_CONFIG, PRIORITY_CONFIG } from '../lib/status'
import { useDraft } from '../lib/drafts'
import { cn } from '../lib/utils'
import { HarnessBadge } from './HarnessBadge'
import { vscodeFileURL } from '../lib/vscode'
import { classifyTool } from '../lib/toolTrail'
import { AttachChips, attachmentsOf, fmtSize, useAttachments } from './attach'
import { CopyTextButton } from './CopyTextButton'

interface Props {
  task: Task
  agents: Agent[]
  /** Someone else's task (via the member filter): transcript only, no actions. */
  readOnly?: boolean
  subscribeTaskEvents: (taskID: string, fn: (ev: TaskEvent) => void) => () => void
  onChanged: () => void
  onClose: () => void
}

type Entry =
  | { kind: 'msg'; data: TaskMessage; key: string }
  | { kind: 'live'; data: TaskEvent; key: string }

// Cap the live buffer so a very long run (thousands of tool events) doesn't
// grow render work without bound; the full history lands in `messages` on done.
const MAX_LIVE = 800

// Client-side attachment guards; the server enforces the same limits.

export function ChatPane({ task, agents, readOnly, subscribeTaskEvents, onChanged, onClose }: Props) {
  const [messages, setMessages] = useState<TaskMessage[]>([])
  const [live, setLive] = useState<TaskEvent[]>([])
  // Draft lives in the module-level store (keyed by task) so typed-but-unsent
  // text survives this pane unmounting — view switches, task switches.
  const [draft, setDraft] = useDraft(`task:${task.id}`)
  // User messages sent this session but not yet re-fetched — echoed into the
  // transcript immediately so a send never leaves the user staring at nothing.
  const [localEcho, setLocalEcho] = useState<TaskMessage[]>([])
  const [sending, setSending] = useState(false)
  // Files picked/pasted/dropped but not yet uploaded — they ride the next
  // send (or Start, for a todo task) into the task's attachment queue. Keyed
  // per task like the draft, so staged files survive view switches too.
  const { pendingFiles, setPendingFiles, addFiles, removeFile, onPasteFiles, onDropFiles } = useAttachments(`task:${task.id}`, readOnly)
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const [pickedAgent, setPickedAgent] = useState(task.assigned_agent_id || agents[0]?.id || '')
  const [showDelete, setShowDelete] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [showArchive, setShowArchive] = useState(false)
  const [archiving, setArchiving] = useState(false)
  const [retrying, setRetrying] = useState(false)
  const scrollerRef = useRef<HTMLDivElement | null>(null)
  const autoScrollRef = useRef(true)
  // Mirrors autoScrollRef for rendering the "jump to latest" pill.
  const [pinned, setPinned] = useState(true)

  const agent = agents.find((a) => a.id === task.assigned_agent_id)
  // The daemon owns the per-task workspace path and reports it back after the
  // first dispatch; before that it's absent and deep links are suppressed.
  const workdir = task.workspace_path || undefined

  useEffect(() => {
    let cancelled = false
    setLive([])
    setLocalEcho([])
    setPickedAgent(task.assigned_agent_id || agents[0]?.id || '')
    autoScrollRef.current = true
    setPinned(true)
    api.taskMessages(task.id).then((m) => { if (!cancelled) setMessages(m) }).catch(() => {})
    return () => { cancelled = true }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [task.id])

  useEffect(() => {
    return subscribeTaskEvents(task.id, (ev) => {
      if (ev.kind === 'done') {
        api.taskMessages(task.id).then(setMessages).catch(() => {})
        setLive([])
        setLocalEcho([])
      } else {
        setLive((prev) => (prev.length >= MAX_LIVE ? [...prev.slice(-(MAX_LIVE - 1)), ev] : [...prev, ev]))
      }
    })
  }, [task.id, subscribeTaskEvents])

  useEffect(() => {
    const el = scrollerRef.current
    if (el && autoScrollRef.current) el.scrollTop = el.scrollHeight
  }, [messages, live, localEcho])

  const onScroll = () => {
    const el = scrollerRef.current
    if (!el) return
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 60
    autoScrollRef.current = atBottom
    setPinned(atBottom)
  }

  const jumpToLatest = () => {
    const el = scrollerRef.current
    if (!el) return
    el.scrollTop = el.scrollHeight
    autoScrollRef.current = true
    setPinned(true)
  }

  const entries = useMemo<Entry[]>(() => {
    const out: Entry[] = []
    for (const m of messages) out.push({ kind: 'msg', data: m, key: `m-${m.id}` })
    for (const m of localEcho) out.push({ kind: 'msg', data: m, key: `e-${m.id}` })
    for (let i = 0; i < live.length; i++) out.push({ kind: 'live', data: live[i], key: `l-${i}` })
    return out
  }, [messages, localEcho, live])

  // Collapse runs of tool calls into one summary row so the transcript reads as
  // a conversation, not a wall of "Bash 4 lines" blocks. The raw blocks stay one
  // click away.
  const grouped = useMemo(() => groupEntries(entries), [entries])

  // A task can get stuck in `running` if the agent crashed after emitting
  // an error event but before the daemon flushed the terminal done frame
  // (e.g. WS drop, daemon segfault). The trailing error bubble is our
  // signal that the run is effectively dead — surface Retry so the user
  // isn't trapped behind a Stop button that does nothing.
  const lastEntryIsError = useMemo(() => {
    if (entries.length === 0) return false
    const last = entries[entries.length - 1]
    return last.data.kind === 'error'
  }, [entries])
  const canRetry = task.status === 'failed' || (task.status === 'running' && lastEntryIsError)
  const running = task.status === 'running' && !canRetry
  // The backend only accepts chat on review/done (it flips the task back to
  // running itself); everywhere else the composer stays visible for drafting
  // but the send unlocks when the run settles.
  const canSend = !task.archived_at && (task.status === 'review' || task.status === 'done')

  const start = async () => {
    try {
      // Stage attachments first — the dispatcher drains the queue into the
      // run frame, so they're in the workspace before the CLI starts.
      if (pendingFiles.length > 0) {
        await api.uploadTaskAttachments(task.id, pendingFiles)
        setPendingFiles([])
      }
      await api.startTask(task.id, pickedAgent || undefined)
      if (draft.trim()) {
        await api.chatTask(task.id, draft.trim())
        setDraft('')
      }
      onChanged()
    } catch (err) { toast.error((err as Error)?.message || 'start failed') }
  }
  const cancel = async () => {
    try { await api.cancelTask(task.id); onChanged() }
    catch (err) { toast.error((err as Error)?.message || 'cancel failed') }
  }
  const send = async () => {
    const files = pendingFiles
    // An attachment-only send gets a stub prompt (the daemon appends the
    // file list to whatever content we pass).
    const content = draft.trim() || (files.length > 0 ? 'Please look at the attached file(s).' : '')
    if (!content || sending || !canSend) return
    setSending(true)
    try {
      let attMeta: { name: string; size: number }[] = []
      if (files.length > 0) {
        const res = await api.uploadTaskAttachments(task.id, files)
        attMeta = res.attachments.map((a) => ({ name: a.name, size: a.size }))
      }
      await api.chatTask(task.id, content)
      // Success: echo immediately (the row is persisted server-side but the
      // transcript only re-fetches on the next done frame) and clear the
      // draft. On failure the draft stays put — nothing typed is ever lost.
      setLocalEcho((prev) => [...prev, {
        id: `local-${prev.length}-${content.length}`,
        task_id: task.id,
        role: 'user',
        kind: 'text',
        content,
        meta: attMeta.length > 0 ? { attachments: attMeta } : undefined,
        created_at: '',
      }])
      setDraft('')
      setPendingFiles([])
      onChanged()
    } catch (err) {
      // Uploaded-but-unsent files stay in the server queue and ride the next
      // successful dispatch; the local chips stay so the user sees them.
      toast.error((err as Error)?.message || 'chat failed')
    } finally {
      setSending(false)
    }
  }
  const retry = async () => {
    setRetrying(true)
    try { await api.retryTask(task.id); onChanged() }
    catch (err) { toast.error((err as Error)?.message || 'retry failed') }
    finally { setRetrying(false) }
  }
  const complete = async () => {
    try { await api.completeTask(task.id); onChanged() }
    catch (err) { toast.error((err as Error)?.message || 'complete failed') }
  }
  const confirmDelete = async () => {
    setDeleting(true)
    try {
      await api.deleteTask(task.id)
      toast.success('Task deleted.')
      setShowDelete(false)
      onClose()
      onChanged()
    } catch (err) {
      // Backend says the row is already gone — most likely deleted from
      // another tab while this one held a stale snapshot. Treat it as the
      // success terminal state instead of stranding the user with a raw
      // error code in a dialog they can't close cleanly.
      if (err instanceof ApiError && err.code === 'task_not_found') {
        toast.info('Task already deleted.')
        setShowDelete(false)
        onClose()
        onChanged()
      } else {
        toast.error((err as Error)?.message || 'delete failed')
      }
    } finally {
      setDeleting(false)
    }
  }
  const confirmArchive = async () => {
    setArchiving(true)
    try {
      await api.archiveTask(task.id)
      toast.success('Task archived. Open the Archived dialog to view the report.')
      setShowArchive(false)
      onClose()
      onChanged()
    } catch (err) {
      toast.error((err as Error)?.message || 'archive failed')
    } finally {
      setArchiving(false)
    }
  }

  const statusCfg = STATUS_CONFIG[task.status]
  const priorityCfg = task.priority ? PRIORITY_CONFIG[task.priority] : null

  return (
    <aside className="flex h-full w-full min-w-0 flex-col border-l border-border bg-card">
      <input
        ref={fileInputRef}
        type="file"
        multiple
        hidden
        onChange={(e) => {
          addFiles(e.target.files)
          e.target.value = '' // allow re-picking the same file
        }}
      />
      <header className="flex shrink-0 items-start justify-between gap-3 border-b border-border px-5 py-4">
        <div className="min-w-0 flex-1">
          {/* Clamp long titles so the header stays a header; the full text
              is one hover away via the tooltip. */}
          <h2 className="line-clamp-2 break-words text-lg font-bold leading-snug text-foreground" title={task.title}>{task.title}</h2>
          <div className="mt-1.5 flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
            <span className="inline-flex items-center gap-1.5 rounded border border-border px-1.5 py-0.5 font-bold">
              <span className={cn('h-2 w-2 rounded-full', statusCfg.dotColor)} />
              {statusCfg.label}
            </span>
            {priorityCfg && task.priority && (
              <span className={cn('inline-flex items-center gap-1 rounded border border-border px-1.5 py-0.5 font-bold', priorityCfg.badgeText)}>
                <PriorityIcon priority={task.priority} className="h-3 w-3" inheritColor />
                {priorityCfg.label}
              </span>
            )}
            {task.external_url && task.external_key && (
              <a
                href={task.external_url}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex items-center gap-1 rounded border border-border px-1.5 py-0.5 font-bold text-muted-foreground hover:text-foreground"
                title={`Open ${task.external_key} in Jira`}
              >
                {task.external_key}
                <ExternalLink className="size-3" />
              </a>
            )}
            {workdir && (
              <a
                href={vscodeFileURL(workdir)}
                className="inline-flex items-center gap-1 rounded border border-border px-1.5 py-0.5 font-bold text-muted-foreground hover:text-foreground"
                title={`Open task workspace in VS Code — ${workdir}`}
              >
                <Code className="size-3" />
                VS Code
              </a>
            )}
            {agent && <span className="italic">by {agent.name}</span>}
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {!readOnly && task.status === 'review' && (
            <Button size="sm" variant="outline" className="border-2 border-success text-success font-bold" onClick={complete}>
              <Check className="size-4" />
              Done!
            </Button>
          )}
          {!readOnly && (
            <Button
              variant="ghost"
              size="icon-sm"
              onClick={() => setShowDelete(true)}
              disabled={task.status === 'running'}
              title={task.status === 'running' ? 'Cancel the task before deleting' : 'Delete task'}
              aria-label="Delete task"
              className="text-muted-foreground hover:text-destructive"
            >
              <Trash2 className="size-4" />
            </Button>
          )}
          <Button variant="ghost" size="icon-sm" onClick={onClose} aria-label="Close">
            <X className="size-5" />
          </Button>
        </div>
      </header>

      <Dialog open={showDelete} onOpenChange={(o) => !o && !deleting && setShowDelete(false)}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>Delete task</DialogTitle>
          </DialogHeader>
          <div className="space-y-2 text-sm">
            <p>
              Permanently delete <span className="font-semibold">{task.title}</span>?
            </p>
            <p className="text-xs text-muted-foreground">
              All messages and conversation history for this task will also be removed. This cannot be undone.
            </p>
          </div>
          <DialogFooter>
            <Button type="button" variant="secondary" onClick={() => setShowDelete(false)} disabled={deleting}>Cancel</Button>
            <Button type="button" variant="destructive" onClick={confirmDelete} disabled={deleting}>
              {deleting ? 'Deleting…' : 'Delete'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={showArchive} onOpenChange={(o) => !o && !archiving && setShowArchive(false)}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>Archive task</DialogTitle>
          </DialogHeader>
          <div className="space-y-2 text-sm">
            <p>
              Archive <span className="font-semibold">{task.title}</span>?
            </p>
            <p className="text-xs text-muted-foreground">
              The conversation is folded into a static report you can reopen anytime from
              the Archived dialog. Your runtime must be online to capture the final transcript.
            </p>
            <p className="text-xs font-medium text-destructive">
              This cannot be undone: the live chat history is deleted, and the task's
              workspace directory — including any files the agent created there — is
              removed. Copy out anything you still need first.
            </p>
          </div>
          <DialogFooter>
            <Button type="button" variant="secondary" onClick={() => setShowArchive(false)} disabled={archiving}>Cancel</Button>
            <Button type="button" onClick={confirmArchive} disabled={archiving}>
              {archiving ? 'Archiving…' : 'Archive'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {task.status === 'todo' && readOnly ? (
        <div className="flex-1 overflow-y-auto px-5 py-6">
          <PromptBlock description={task.description} />
          <p className="text-sm text-muted-foreground italic">not started yet~</p>
        </div>
      ) : task.status === 'todo' ? (
        <div className="flex-1 overflow-y-auto px-5 py-6">
          <p className="mb-5 text-sm leading-relaxed text-muted-foreground italic">
            Pick an agent, write a prompt, then hit Start ~
          </p>

          <label className="mb-1.5 block text-sm font-bold text-foreground">Agent</label>
          <Select value={pickedAgent} onValueChange={(v) => setPickedAgent(v ?? '')}>
            <SelectTrigger className="mb-4 w-full border border-border">
              <SelectValue placeholder="pick agent">
                {(v) => (typeof v === 'string' && v ? agents.find((a) => a.id === v)?.name ?? v : 'pick agent')}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              {agents.map((a) => (
                <SelectItem key={a.id} value={a.id}>
                  <span className="flex min-w-0 items-center gap-2">
                    <span className="truncate">{a.name}</span>
                    <HarnessBadge harness={a.harness} />
                    {a.model && (
                      <span className="shrink-0 rounded bg-muted px-1 py-0 font-mono text-[10px] text-muted-foreground">
                        {a.model}
                      </span>
                    )}
                  </span>
                </SelectItem>
              ))}
            </SelectContent>
          </Select>

          <label className="mb-1.5 block text-sm font-bold text-foreground">Prompt</label>
          <Textarea
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onPaste={onPasteFiles}
            rows={5}
            placeholder="What should the agent do?"
            className="mb-2 resize-y border border-border text-base"
          />
          <div onDragOver={(e) => e.preventDefault()} onDrop={onDropFiles}>
            <AttachChips files={pendingFiles} onRemove={removeFile} />
            <button
              type="button"
              onClick={() => fileInputRef.current?.click()}
              className="mb-4 inline-flex items-center gap-1.5 text-xs text-muted-foreground hover:text-foreground"
            >
              <Paperclip className="size-3.5" />
              Attach files (or paste / drop)
            </button>
          </div>

          <Button className="w-full border-2 border-foreground/30 text-base font-bold shadow-[2px_2px_0_var(--border)]" onClick={start} disabled={!pickedAgent}>
            Start Agent →
          </Button>
        </div>
      ) : (
        <div className="relative min-h-0 flex-1">
          <div ref={scrollerRef} onScroll={onScroll} className="h-full overflow-y-auto px-5 py-5">
            <PromptBlock description={task.description} />
            {running && (
              <div className="mb-4 flex items-center gap-2.5">
                <div className="size-4 shrink-0 animate-spin rounded-full border-2 border-muted border-t-foreground" />
                <p className="text-sm text-muted-foreground italic">working on it…</p>
              </div>
            )}
            {entries.length === 0 && !running ? (
              <p className="py-6 text-center text-sm text-muted-foreground italic">no output yet~</p>
            ) : (
              <div className="flex flex-col gap-3">
                {grouped.map((g, i) => (
                  g.kind === 'toolgroup'
                    // While running, the latest tool run mounts open so live
                    // activity is visible; user toggles stick from then on.
                    ? <ToolFold key={g.key} items={g.items} defaultOpen={running && i === grouped.length - 1}>
                        {g.items.map((e) => <Bubble key={e.key} entry={e} workdir={workdir} />)}
                      </ToolFold>
                    : <Bubble key={g.key} entry={g} workdir={workdir} />
                ))}
              </div>
            )}
          </div>
          {!pinned && (
            <button
              type="button"
              onClick={jumpToLatest}
              className="absolute bottom-3 right-5 z-10 inline-flex items-center gap-1 rounded-full border border-border bg-card px-2.5 py-1 text-xs font-bold text-foreground shadow-[2px_2px_0_var(--border)] hover:bg-accent"
            >
              <ArrowDown className="size-3.5" />
              Latest
            </button>
          )}
        </div>
      )}

      {/* Read-only viewers still get the cost line — it's informational, not an action. */}
      {readOnly && task.status !== 'todo' && (
        <UsageFooter task={task} live={live} />
      )}

      {!readOnly && task.status !== 'todo' && (
        <div className="shrink-0 border-t border-border px-5 py-3">
          <UsageBar task={task} live={live} />
          {canRetry && (
            <div className="mb-3 flex items-center justify-between gap-2">
              <span className="text-sm text-destructive italic">agent exited unexpectedly</span>
              <div className="flex items-center gap-2">
                {task.status === 'running' && (
                  <Button
                    variant="outline"
                    size="sm"
                    className="border-2 border-destructive text-destructive font-bold"
                    onClick={cancel}
                    disabled={retrying}
                    title="Mark the task cancelled instead of retrying"
                  >
                    Stop
                  </Button>
                )}
                <Button
                  size="sm"
                  variant="outline"
                  className="border-2 border-brand text-brand font-bold"
                  onClick={retry}
                  disabled={retrying}
                >
                  <RotateCw className={cn('size-4', retrying && 'animate-spin')} />
                  {retrying ? 'Retrying…' : 'Retry'}
                </Button>
              </div>
            </div>
          )}
          {task.status === 'done' && !task.archived_at && (
            <div className="mb-3 flex items-center justify-between gap-2">
              <span className="text-sm text-muted-foreground italic">all done. archive to free the message log?</span>
              <Button size="sm" variant="outline" className="border-border font-bold" onClick={() => setShowArchive(true)}>
                <Archive className="size-4" />
                Archive
              </Button>
            </div>
          )}
          {task.status !== 'failed' && (
            /* One quiet container, same pattern as the chat-mode composer:
               chips + textarea + tools row, no inner boxes. */
            <div
              onDragOver={(e) => e.preventDefault()}
              onDrop={onDropFiles}
              className="rounded-xl border border-border bg-card px-3 pb-2 pt-2.5 transition-colors focus-within:border-foreground/40"
            >
              <AttachChips files={pendingFiles} onRemove={removeFile} />
              <Textarea
                value={draft}
                onChange={(e) => setDraft(e.target.value)}
                onPaste={onPasteFiles}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' && !e.shiftKey) {
                    e.preventDefault()
                    void send()
                  }
                }}
                placeholder={
                  task.archived_at ? 'archived'
                    : !canSend ? 'type now — send unlocks when the run settles…'
                    : 'say something… ↵'
                }
                disabled={!!task.archived_at}
                className="min-h-[40px] resize-none rounded-none border-0 bg-transparent p-0 text-base shadow-none focus-visible:border-0 focus-visible:ring-0 dark:bg-transparent"
              />
              <div className="mt-1.5 flex items-center gap-1">
                <button
                  type="button"
                  onClick={() => fileInputRef.current?.click()}
                  disabled={!!task.archived_at}
                  aria-label="Attach files"
                  title="Attach files (or paste / drop)"
                  className="rounded-md p-1.5 text-muted-foreground hover:bg-muted hover:text-foreground disabled:pointer-events-none disabled:opacity-40"
                >
                  <Paperclip className="size-4" />
                </button>
                <div className="flex-1" />
                {running ? (
                  <button
                    type="button"
                    onClick={cancel}
                    className="rounded-md px-2.5 py-1.5 text-xs font-bold text-destructive hover:bg-destructive/10"
                  >
                    Stop
                  </button>
                ) : (
                  <button
                    type="button"
                    onClick={send}
                    disabled={!canSend || sending || (!draft.trim() && pendingFiles.length === 0)}
                    aria-label="Send message"
                    className="rounded-lg bg-primary p-2 text-primary-foreground transition-opacity hover:opacity-90 disabled:opacity-40"
                  >
                    <Send className="size-4" />
                  </button>
                )}
              </div>
            </div>
          )}
        </div>
      )}
    </aside>
  )
}

// liveTurnUsage pulls the in-flight turn's token usage from the live status
// events. The agent reports usage in its terminal `result` event, which the
// daemon forwards as a status frame before the task row is updated — so during
// a running turn this is the only place the just-spent tokens appear.
function liveTurnUsage(live: TaskEvent[]): {
  input: number; output: number; cacheCreate: number; cacheRead: number; cost: number
} | null {
  for (let i = live.length - 1; i >= 0; i--) {
    const ev = live[i]
    if (ev.kind !== 'status' || !ev.meta || typeof ev.meta !== 'object') continue
    const m = ev.meta as Record<string, unknown>
    const num = (k: string) => (typeof m[k] === 'number' ? (m[k] as number) : 0)
    const input = num('input_tokens')
    const output = num('output_tokens')
    const cacheCreate = num('cache_creation_input_tokens')
    const cacheRead = num('cache_read_input_tokens')
    const cost = num('cost_usd')
    if (input || output || cacheCreate || cacheRead || cost) {
      return { input, output, cacheCreate, cacheRead, cost }
    }
  }
  return null
}

// UsageBar shows the conversation's cumulative token usage and cost. The task
// row carries totals summed across past turns; while a turn is still running
// we add the live turn's usage (not yet folded into the row) so the figure
// stays current. Renders nothing until there's something to show.
function UsageBar({ task, live }: { task: Task; live: TaskEvent[] }) {
  const turn = task.status === 'running' ? liveTurnUsage(live) : null
  const input = (task.input_tokens ?? 0) + (turn?.input ?? 0)
  const output = (task.output_tokens ?? 0) + (turn?.output ?? 0)
  const cache = (task.cache_creation_input_tokens ?? 0) + (task.cache_read_input_tokens ?? 0)
    + (turn?.cacheCreate ?? 0) + (turn?.cacheRead ?? 0)
  const cost = (task.cost_usd ?? 0) + (turn?.cost ?? 0)
  if (!input && !output && !cache && !cost) return null
  return (
    <div className="mb-3 flex items-center gap-x-3 gap-y-1 flex-wrap text-xs text-muted-foreground">
      <span className="flex items-center gap-1 font-medium">
        <Coins className="size-3.5" />
        <span>{formatTokens(input + output)} tokens</span>
      </span>
      <span>↑ {formatTokens(input)} in</span>
      <span>↓ {formatTokens(output)} out</span>
      {cache > 0 && <span>{formatTokens(cache)} cached</span>}
      {cost > 0 && <span className="font-medium text-foreground">${cost.toFixed(cost < 0.01 ? 4 : 2)}</span>}
    </div>
  )
}

// UsageFooter is the read-only variant: just the usage line, no actions.
// Renders nothing (not even the border) when there's no usage to show.
function UsageFooter({ task, live }: { task: Task; live: TaskEvent[] }) {
  const hasUsage = (task.input_tokens ?? 0) || (task.output_tokens ?? 0)
    || (task.cache_creation_input_tokens ?? 0) || (task.cache_read_input_tokens ?? 0)
    || (task.cost_usd ?? 0) || (task.status === 'running' && liveTurnUsage(live))
  if (!hasUsage) return null
  return (
    <div className="shrink-0 border-t border-border px-5 pt-3">
      <UsageBar task={task} live={live} />
    </div>
  )
}

// PromptBlock shows the original task prompt (task.description — what the user
// typed when creating the task) at the top of the transcript, aligned right
// like every other user utterance so the "who's speaking" language stays one
// rule.
function PromptBlock({ description }: { description?: string }) {
  if (!description?.trim()) return null
  return (
    <div className="mb-4 ml-auto w-fit max-w-[85%]">
      <p className="mb-1 text-right text-xs font-bold uppercase tracking-wide text-muted-foreground">Prompt</p>
      <div className="whitespace-pre-wrap break-words rounded-lg bg-accent px-3.5 py-2 text-sm leading-relaxed">
        {description}
      </div>
    </div>
  )
}

type ToolGroupItem = { kind: 'toolgroup'; items: Entry[]; key: string }
type GroupedItem = Entry | ToolGroupItem

function isToolEntry(e: Entry): boolean {
  return e.data.kind === 'tool_use' || e.data.kind === 'tool_result'
}

// groupEntries folds consecutive tool_use/tool_result entries into a single
// toolgroup, leaving prompts, agent text and errors as standalone entries — so
// the transcript renders as a conversation with collapsed tool runs between
// turns rather than one block per call.
function groupEntries(entries: Entry[]): GroupedItem[] {
  const out: GroupedItem[] = []
  let run: Entry[] = []
  const flush = () => {
    if (run.length) {
      out.push({ kind: 'toolgroup', items: run, key: `tg-${run[0].key}` })
      run = []
    }
  }
  for (const e of entries) {
    if (isToolEntry(e)) run.push(e)
    else { flush(); out.push(e) }
  }
  flush()
  return out
}

function Bubble({ entry, workdir }: { entry: Entry; workdir?: string }) {
  const txt = 'text-sm leading-relaxed'
  const role = entry.kind === 'msg' ? entry.data.role : (entry.data.kind === 'error' ? 'system' : 'agent')
  const kind = entry.kind === 'msg' ? entry.data.kind : entry.data.kind
  const content = entry.data.content
  // Both live TaskEvents and persisted TaskMessages carry the tool name.
  const name = entry.data.name
  if (!content && !name) return null

  if (role === 'user') {
    const atts = attachmentsOf(entry.data.meta)
    return (
      <div className="self-end max-w-[80%]">
        <div className={cn('whitespace-pre-wrap break-words rounded-lg bg-accent px-3.5 py-2', txt)}>
          {content}
        </div>
        {atts.length > 0 && (
          <div className="mt-1 flex flex-wrap justify-end gap-1">
            {atts.map((a, i) => (
              <span key={`${a.name}-${i}`} className="inline-flex max-w-56 items-center gap-1 rounded border border-border bg-muted/60 px-1.5 py-0.5 text-xs text-muted-foreground">
                <Paperclip className="size-3 shrink-0" />
                <span className="truncate">{a.name}</span>
                {typeof a.size === 'number' && a.size > 0 && <span className="shrink-0">{fmtSize(a.size)}</span>}
              </span>
            ))}
          </div>
        )}
      </div>
    )
  }

  // Same compact treatment as chat mode: a tool call renders as one
  // classified action line (label + target); raw result bodies are noise and
  // the group headline already summarizes milestones.
  if (kind === 'tool_result') return null
  if (kind === 'tool_use') {
    const cls = classifyTool(name, entry.data.meta)
    return (
      <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
        <span className="font-bold">{cls.label}</span>
        {cls.detail && <span className="truncate font-mono">{cls.detail}</span>}
      </div>
    )
  }

  if (role === 'system' || kind === 'error') {
    return (
      <div className="max-w-[90%]">
        <p className="mb-1 text-sm font-bold text-destructive">Error!</p>
        <div className={cn('whitespace-pre-wrap rounded border-2 border-destructive/40 bg-destructive/5 px-3 py-2 text-destructive', txt)}>
          {content}
        </div>
      </div>
    )
  }

  return (
    <div className="group/response max-w-[90%]">
      <div className={cn(
        'relative rounded-lg border border-border/60 bg-card px-3.5 py-2 pr-9 text-foreground', txt,
      )}>
        <Markdown workdir={workdir}>{content || ''}</Markdown>
        <CopyTextButton text={content || ''} className="absolute right-1.5 top-1.5 opacity-50 group-hover/response:opacity-100 focus-visible:opacity-100" />
      </div>
    </div>
  )
}
