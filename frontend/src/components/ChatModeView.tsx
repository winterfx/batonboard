import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { MessageSquarePlus, MessageSquare, Send, Folder, FolderOpen, Plus, ChevronDown, ChevronLeft, ChevronsLeft, ChevronsRight, Wrench, Coins, Trash2, Archive, FileText, Paperclip, Square, Loader2, Clock } from 'lucide-react'
import { toast } from 'sonner'
import {
  api, ApiError,
  type Agent, type Conversation, type ConversationMessage, type ConversationReport,
} from '../api/client'
import type { RuntimeState, TaskEvent } from '../hooks/useDashboardWS'
import { Markdown } from './Markdown'
import { AgentAvatar } from './AgentAvatar'
import { ModeTabs } from './ModeTabs'
import { AttachChips, attachmentsOf, fmtSize, useAttachments } from './attach'
import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogFooter, DialogDescription,
} from '@/components/ui/dialog'
import { cn } from '../lib/utils'
import { relative } from '../lib/time'
import { useDraft } from '../lib/drafts'
import { HarnessBadge } from './HarnessBadge'
import { classifyTool } from '../lib/toolTrail'
import { openConversationReport } from '../lib/openReport'
import { ToolFold, formatTokens, summarizeTools } from './transcript'
import { CopyTextButton } from './CopyTextButton'

interface Props {
  agents: Agent[]
  runtimes: Map<string, RuntimeState>
  liveConversations: Map<string, Conversation>
  deletedConversationIDs: Set<string>
  subscribeConversationEvents: (conversationID: string, fn: (ev: TaskEvent) => void) => () => void
  // Live WS-derived running state per conversation (absent = no event seen
  // yet; fall back to the list snapshot's `running`). Drives the sidebar
  // loading indicator.
  conversationRunning: Map<string, boolean>
  // Switch back to the kanban board (Tasks ⇄ Chat sibling modes).
  onSwitchToBoard: () => void
  // Bumped by the rail's mode-aware "Archived" button (chat mode) to open the
  // archived-conversations dialog. A counter, not a boolean, so re-clicking
  // re-opens even after the user closed it.
  archiveOpenTick: number
}

// The open conversation, remembered at module level so switching Dashboard
// views (which unmounts this whole surface) comes back to the same thread —
// and with it the composer draft (see lib/drafts.ts).
let lastSelectedID: string | null = null

// ChatModeView is the top-level chat surface, a sibling of the kanban board. A
// conversation is a free-form thread where each message @-targets an agent;
// agents share the conversation's workspace but each keeps its own resumed
// session (see the Go conversations subsystem). Left: thread list. Right:
// transcript + an @-mention composer.
export function ChatModeView({ agents, runtimes, liveConversations, deletedConversationIDs, subscribeConversationEvents, conversationRunning, onSwitchToBoard, archiveOpenTick }: Props) {
  const [list, setList] = useState<Conversation[]>([])
  const [archivedList, setArchivedList] = useState<Conversation[]>([])
  const [showArchived, setShowArchived] = useState(false)
  const [selectedID, setSelectedIDState] = useState<string | null>(() => lastSelectedID)
  const setSelectedID = (id: string | null) => {
    lastSelectedID = id
    setSelectedIDState(id)
  }
  const [showCreate, setShowCreate] = useState(false)
  const [listCollapsed, setListCollapsed] = useState(false)
  const [pendingDelete, setPendingDelete] = useState<Conversation | null>(null)
  const [deleting, setDeleting] = useState(false)
  // When an archived thread's report is opened, its per-agent session list. One
  // agent → open directly; several → the chooser dialog lets the user pick.
  const [reportChoices, setReportChoices] = useState<{ conv: Conversation; reports: ConversationReport[] } | null>(null)

  const viewReports = async (c: Conversation) => {
    try {
      const reports = await api.conversationReports(c.id)
      if (reports.length === 0) {
        toast.error('no report')
        return
      }
      if (reports.length === 1) {
        await openConversationReport(c.id, reports[0].session_id, c.title || '新对话')
        return
      }
      setReportChoices({ conv: c, reports })
    } catch (err) {
      toast.error((err as Error)?.message || 'report unavailable')
    }
  }

  // The rail's "Archived" button (chat mode) bumps archiveOpenTick to open the
  // archived-conversations dialog. tick starts at 0 (don't auto-open on mount).
  useEffect(() => {
    if (archiveOpenTick > 0) setShowArchived(true)
  }, [archiveOpenTick])

  const confirmDelete = async () => {
    if (!pendingDelete) return
    setDeleting(true)
    try {
      await api.deleteConversation(pendingDelete.id)
      if (selectedID === pendingDelete.id) setSelectedID(null)
      setPendingDelete(null)
      loadLists()
    } catch (err) {
      toast.error((err as Error)?.message || 'delete failed')
    } finally {
      setDeleting(false)
    }
  }

  // Archive is terminal: it caches the report then PURGES the DB messages, so we
  // confirm first (via pendingArchive) rather than fire on click.
  const [pendingArchive, setPendingArchive] = useState<Conversation | null>(null)
  const [archiving, setArchiving] = useState(false)
  const confirmArchive = async () => {
    if (!pendingArchive) return
    setArchiving(true)
    try {
      await api.archiveConversation(pendingArchive.id)
      if (selectedID === pendingArchive.id) setSelectedID(null)
      setPendingArchive(null)
      loadLists()
    } catch (err) {
      toast.error((err as Error)?.message || 'archive failed')
    } finally {
      setArchiving(false)
    }
  }

  // The local (desktop) runtime — chat is single-user, so the first online one
  // is the one we browse + run on.
  const onlineRuntimeID = useMemo(
    () => Array.from(runtimes.values()).find((r) => r.status === 'online')?.runtime_id ?? '',
    [runtimes],
  )

  const loadList = () => { api.listConversations().then(setList).catch(() => {}) }
  const loadArchived = () => { api.listConversations(true).then(setArchivedList).catch(() => {}) }
  const loadLists = () => { loadList(); loadArchived() }
  useEffect(() => { loadLists() }, [])

  // Fold live conversation_update frames over the fetched list so titles/last
  // active times refresh without a manual reload, and bump the just-touched
  // thread to the top. Archived threads (archived_at set) drop out of the active
  // list — a just-archived thread arrives here via a conversation_update frame.
  const merged = useMemo(() => {
    const map = new Map<string, Conversation>()
    for (const c of list) map.set(c.id, c)
    for (const [id, c] of liveConversations) map.set(id, c)
    for (const id of deletedConversationIDs) map.delete(id)
    return Array.from(map.values())
      .filter((c) => !c.archived_at)
      .sort((a, b) => b.last_active_at.localeCompare(a.last_active_at))
  }, [list, liveConversations, deletedConversationIDs])

  // Group conversations by their workspace (project). merged is sorted by
  // recency, so a project's first appearance order = most-recent-activity order.
  const projects = useMemo(() => {
    const m = new Map<string, Conversation[]>()
    for (const c of merged) {
      const arr = m.get(c.workspace_path)
      if (arr) arr.push(c)
      else m.set(c.workspace_path, [c])
    }
    return Array.from(m.entries()).map(([path, convs]) => ({ path, convs }))
  }, [merged])

  // Per-project fold state, persisted so the sidebar keeps its shape across
  // restarts. Keyed by workspace path; absent = expanded.
  const [foldedProjects, setFoldedProjects] = useState<Set<string>>(() => {
    try {
      return new Set<string>(JSON.parse(localStorage.getItem('chat.foldedProjects') || '[]'))
    } catch {
      return new Set()
    }
  })
  const toggleProject = (path: string) => {
    setFoldedProjects((prev) => {
      const next = new Set(prev)
      if (next.has(path)) next.delete(path)
      else next.add(path)
      localStorage.setItem('chat.foldedProjects', JSON.stringify(Array.from(next)))
      return next
    })
  }

  // Start another conversation in an existing project (reuses its workspace —
  // no directory picker).
  const newConversationInProject = async (ws: string) => {
    try {
      const { id } = await api.createConversation({ workspace_path: ws })
      await api.listConversations().then(setList)
      setSelectedID(id)
    } catch (err) {
      toast.error((err as Error)?.message || 'create failed')
    }
  }

  return (
    <div className="flex h-full w-full min-w-0 flex-col">
      {/* Top bar: Tasks ⇄ Chat switch. Single row structurally identical to
          the board header (bordered trigger, tabs, inline stats) so nothing
          jumps when switching modes. */}
      <header className="flex shrink-0 items-center gap-2.5 border-b border-border px-6 py-4">
        <ModeTabs active="chat" onChange={(v) => v === 'board' && onSwitchToBoard()} />
        <p className="text-xs text-muted-foreground">
          {projects.length} projects · {merged.length} chats
        </p>
      </header>

      <div className="flex min-h-0 flex-1 w-full min-w-0">
      {/* Collapsed: a slim strip to reopen the chats list. */}
      {listCollapsed && (
        <div className="flex w-10 shrink-0 flex-col items-center border-r border-border bg-card py-3">
          <Button variant="ghost" size="icon-sm" onClick={() => setListCollapsed(false)} aria-label="Show projects" title="Show projects" className="text-muted-foreground">
            <ChevronsRight className="size-4" />
          </Button>
        </div>
      )}
      {/* Thread list (collapsible) */}
      <aside className={cn('flex w-72 shrink-0 flex-col border-r border-border bg-card', listCollapsed && 'hidden')}>
        <div className="flex items-center justify-between border-b border-border px-4 py-3">
          <h2 className="text-base font-bold">Projects</h2>
          <div className="flex items-center gap-0.5">
            <Button size="icon-sm" variant="ghost" onClick={() => setShowCreate(true)} aria-label="New project chat" title="New chat in a new project">
              <MessageSquarePlus className="size-4" />
            </Button>
            <Button size="icon-sm" variant="ghost" onClick={() => setListCollapsed(true)} aria-label="Hide projects" title="Hide projects" className="text-muted-foreground">
              <ChevronsLeft className="size-4" />
            </Button>
          </div>
        </div>
        <div className="flex-1 overflow-y-auto">
          {projects.length === 0 ? (
            <p className="px-4 py-6 text-sm text-muted-foreground italic">no chats yet~</p>
          ) : (
            projects.map((p) => {
              const folded = foldedProjects.has(p.path)
              const isConvRunning = (c: Conversation) => conversationRunning.get(c.id) ?? Boolean(c.running)
              const anyRunning = p.convs.some(isConvRunning)
              return (
              <div key={p.path} className="border-b border-border/60">
                {/* Project header: folder name + fold toggle. Adding a
                    conversation lives at the bottom of this project's list
                    (below), so it doesn't read as a duplicate of the top
                    "new project" button. */}
                <button
                  onClick={() => toggleProject(p.path)}
                  aria-expanded={!folded}
                  title={p.path}
                  className="flex w-full min-w-0 items-center gap-1.5 bg-muted/30 px-3 py-2 text-left hover:bg-muted/60"
                >
                  <ChevronDown className={cn('size-3.5 shrink-0 text-muted-foreground transition-transform', folded && '-rotate-90')} />
                  {folded
                    ? <Folder className="size-3.5 shrink-0 text-brand" />
                    : <FolderOpen className="size-3.5 shrink-0 text-brand" />}
                  <span className="line-clamp-1 text-xs font-bold text-foreground">{baseName(p.path)}</span>
                  {/* Folded projects still surface in-flight work: spinner + count. */}
                  {folded && anyRunning && (
                    <Loader2 className="ml-auto size-3 shrink-0 animate-spin text-brand" />
                  )}
                  {folded && (
                    <span className={cn('shrink-0 text-xs text-muted-foreground', !anyRunning && 'ml-auto')}>
                      {p.convs.length}
                    </span>
                  )}
                </button>
                {/* Conversations in this project (each with hover archive + delete). */}
                {!folded && p.convs.map((c) => {
                  const isRunning = isConvRunning(c)
                  return (
                  <div
                    key={c.id}
                    className={cn(
                      'group/conv flex items-center pr-1 hover:bg-accent/50',
                      selectedID === c.id && 'bg-accent',
                    )}
                  >
                    <button
                      onClick={() => setSelectedID(c.id)}
                      className="flex min-w-0 flex-1 items-center gap-2 py-2 pl-8 text-left"
                    >
                      {isRunning
                        ? <Loader2 className="size-3.5 shrink-0 animate-spin text-brand" />
                        : <MessageSquare className="size-3.5 shrink-0 text-muted-foreground" />}
                      <span className="line-clamp-1 min-w-0 flex-1 text-sm text-foreground">{c.title || '新对话'}</span>
                      <span
                        className="shrink-0 text-[11px] text-muted-foreground/70"
                        title={`开始于 ${startedAtLabel(c.created_at)}`}
                      >
                        {relative(c.created_at)}
                      </span>
                    </button>
                    <button
                      onClick={() => setPendingArchive(c)}
                      aria-label="Archive conversation"
                      title="Archive conversation"
                      className="shrink-0 rounded p-1 text-muted-foreground opacity-0 hover:text-foreground group-hover/conv:opacity-100"
                    >
                      <Archive className="size-3.5" />
                    </button>
                    <button
                      onClick={() => setPendingDelete(c)}
                      aria-label="Delete conversation"
                      title="Delete conversation"
                      className="shrink-0 rounded p-1 text-muted-foreground opacity-0 hover:text-destructive group-hover/conv:opacity-100"
                    >
                      <Trash2 className="size-3.5" />
                    </button>
                  </div>
                  )
                })}
                {/* New conversation: reads as a continuation of this project's
                    list (L2 indent), not a duplicate of the top-right button. */}
                {!folded && (
                  <button
                    onClick={() => newConversationInProject(p.path)}
                    className="flex w-full items-center gap-2 py-2 pl-8 text-left text-sm text-muted-foreground hover:bg-accent/50 hover:text-foreground"
                    aria-label="New conversation in this project"
                    title="New conversation in this project"
                  >
                    <Plus className="size-3.5 shrink-0" />
                    <span>新对话</span>
                  </button>
                )}
              </div>
              )
            })
          )}

        </div>
      </aside>

      {/* Transcript */}
      <div className="flex min-w-0 flex-1 flex-col">
        {selectedID ? (
          <ConversationThread
            key={selectedID}
            conversationID={selectedID}
            usage={merged.find((c) => c.id === selectedID)}
            agents={agents}
            subscribeConversationEvents={subscribeConversationEvents}
            onActivity={loadList}
          />
        ) : (
          <div className="flex flex-1 items-center justify-center">
            <p className="text-sm text-muted-foreground italic">pick a chat, or start a new one ~</p>
          </div>
        )}
      </div>
      </div>

      <CreateConversationDialog
        open={showCreate}
        runtimeID={onlineRuntimeID}
        onClose={() => setShowCreate(false)}
        onCreated={(id) => {
          setShowCreate(false)
          loadList()
          setSelectedID(id)
        }}
      />

      <Dialog open={!!pendingDelete} onOpenChange={(o) => !o && !deleting && setPendingDelete(null)}>
        <DialogContent className="max-w-sm">
          <DialogHeader>
            <DialogTitle>Delete conversation</DialogTitle>
            <DialogDescription>
              Permanently delete <span className="font-semibold">{pendingDelete?.title || '新对话'}</span> and
              all its messages? The workspace files aren't touched. This can't be undone.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="secondary" onClick={() => setPendingDelete(null)} disabled={deleting}>Cancel</Button>
            <Button variant="destructive" onClick={confirmDelete} disabled={deleting}>
              {deleting ? 'Deleting…' : 'Delete'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={!!pendingArchive} onOpenChange={(o) => !o && !archiving && setPendingArchive(null)}>
        <DialogContent className="max-w-sm">
          <DialogHeader>
            <DialogTitle>归档对话</DialogTitle>
            <DialogDescription>
              归档 <span className="font-semibold">{pendingArchive?.title || '新对话'}</span> 会生成报告并
              <span className="font-semibold">从库中清除原始消息</span>，之后只能查看报告，无法恢复为可继续的对话。需要 daemon 在线。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="secondary" onClick={() => setPendingArchive(null)} disabled={archiving}>Cancel</Button>
            <Button onClick={confirmArchive} disabled={archiving}>
              {archiving ? 'Archiving…' : 'Archive'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={!!reportChoices} onOpenChange={(o) => !o && setReportChoices(null)}>
        <DialogContent className="max-w-sm">
          <DialogHeader>
            <DialogTitle>查看报告</DialogTitle>
            <DialogDescription>
              这个会话有多个 agent，各自一份报告。选一个打开：
            </DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-1.5">
            {reportChoices?.reports.map((rp) => (
              <Button
                key={rp.session_id}
                variant="secondary"
                className="justify-start"
                onClick={() => {
                  openConversationReport(reportChoices.conv.id, rp.session_id, `${reportChoices.conv.title || '新对话'} — ${rp.agent_name}`)
                    .catch((err) => toast.error((err as Error)?.message || 'report unavailable'))
                  setReportChoices(null)
                }}
              >
                <FileText className="size-3.5 shrink-0" />
                <span className="line-clamp-1">{rp.agent_name}</span>
              </Button>
            ))}
          </div>
        </DialogContent>
      </Dialog>

      <Dialog open={showArchived} onOpenChange={setShowArchived}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2"><Archive className="size-4" /> 已归档对话</DialogTitle>
            <DialogDescription>
              归档后原始消息已从库中清除，只保留可查看的报告。点条目查看报告。
            </DialogDescription>
          </DialogHeader>
          {archivedList.length === 0 ? (
            <p className="py-6 text-center text-sm text-muted-foreground">没有已归档的对话。</p>
          ) : (
            <div className="flex max-h-[60vh] flex-col gap-0.5 overflow-y-auto">
              {archivedList.map((c) => (
                <div key={c.id} className="group/arch flex items-center gap-1 rounded pr-1 hover:bg-accent/50">
                  <button
                    onClick={() => viewReports(c)}
                    disabled={!c.has_report}
                    className="flex min-w-0 flex-1 items-center gap-2 py-2 pl-2 text-left disabled:opacity-50"
                    title={c.has_report ? '查看报告' : '无报告'}
                  >
                    <FileText className="size-3.5 shrink-0 text-muted-foreground/60" />
                    <span className="line-clamp-1 text-sm">{c.title || '新对话'}</span>
                    <span className="shrink-0 text-xs text-muted-foreground/60">{baseName(c.workspace_path)}</span>
                    <span className="ml-auto shrink-0 text-[11px] text-muted-foreground/60" title={`开始于 ${startedAtLabel(c.created_at)}`}>
                      {relative(c.created_at)}
                    </span>
                  </button>
                  <button
                    onClick={() => setPendingDelete(c)}
                    aria-label="Delete conversation"
                    title="删除"
                    className="shrink-0 rounded p-1 text-muted-foreground opacity-0 hover:text-destructive group-hover/arch:opacity-100"
                  >
                    <Trash2 className="size-3.5" />
                  </button>
                </div>
              ))}
            </div>
          )}
        </DialogContent>
      </Dialog>
    </div>
  )
}

type Entry =
  | { kind: 'msg'; data: ConversationMessage; key: string }
  | { kind: 'live'; data: TaskEvent; key: string }

function ConversationThread({
  conversationID, usage, agents, subscribeConversationEvents, onActivity,
}: {
  conversationID: string
  usage?: Conversation
  agents: Agent[]
  subscribeConversationEvents: (id: string, fn: (ev: TaskEvent) => void) => () => void
  onActivity: () => void
}) {
  const [workspace, setWorkspace] = useState('')
  const [messages, setMessages] = useState<ConversationMessage[]>([])
  const [live, setLive] = useState<TaskEvent[]>([])
  // Wall-clock start of each in-flight turn (keyed like liveTurns' lanes),
  // stamped when its first event arrives. TaskEvents carry no timestamp, so
  // this local approximation shows the start time from the first moment; the
  // settled TurnBlock replaces it with the persisted created_at on refetch.
  const liveStartRef = useRef<Map<string, number>>(new Map())
  const [running, setRunning] = useState(false)
  // Agents with an in-flight turn per the server's load-time snapshot. Fills
  // the gap when the thread is opened mid-batch: each gets a spinner card
  // until its own live events (or terminal signal) arrive.
  const [inflightAgents, setInflightAgents] = useState<string[]>([])
  // User messages sitting in the server's follow-up queue (sent mid-batch, not
  // yet dispatched). They render as a dimmed "waiting" bubble below the live
  // turns — not as settled history — until their batch starts.
  const [queuedIDs, setQueuedIDs] = useState<Set<string>>(new Set())
  // Once any WS event for this conversation has been seen, the stream is the
  // authority on running state — a slower load-time snapshot must not clobber it.
  const wsSeenRef = useRef(false)
  // Draft lives in the module-level store (keyed by conversation) so
  // typed-but-unsent text survives this thread unmounting — view switches,
  // thread switches.
  const [draft, setDraft] = useDraft(`conv:${conversationID}`)
  const [showMentions, setShowMentions] = useState(false)
  const [mentionIndex, setMentionIndex] = useState(0)
  // Explicit target picked via the routing chip; behaves like an implicit @
  // (rides target_agent_ids on the next send). Cleared once the server's
  // sticky target takes over.
  const [pinnedTarget, setPinnedTarget] = useState<string | null>(null)
  const [showTargetPicker, setShowTargetPicker] = useState(false)
  // Files staged for the next send; they ride the conversation's attachment
  // queue into the shared workspace. Keyed per conversation like the draft,
  // so staged files survive view switches too.
  const { pendingFiles, setPendingFiles, addFiles, removeFile, onPasteFiles, onDropFiles } = useAttachments(`conv:${conversationID}`)
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const composerRef = useRef<HTMLTextAreaElement | null>(null)
  // Caret position in the composer, tracked so the @-mention picker works on
  // the token the caret sits in — not just an @ at the end of the draft.
  const [caret, setCaret] = useState(0)
  const scrollerRef = useRef<HTMLDivElement | null>(null)
  const autoScrollRef = useRef(true)

  const agentById = useMemo(() => {
    const m = new Map<string, Agent>()
    for (const a of agents) m.set(a.id, a)
    return m
  }, [agents])

  useEffect(() => {
    let cancelled = false
    setLive([]); setRunning(false); setInflightAgents([]); setQueuedIDs(new Set())
    wsSeenRef.current = false
    autoScrollRef.current = true
    api.getConversation(conversationID)
      .then((d) => {
        if (cancelled) return
        setWorkspace(d.workspace_path); setMessages(d.messages)
        setQueuedIDs(new Set(d.queued_message_ids ?? []))
        if (!wsSeenRef.current) {
          setRunning(Boolean(d.running))
          setInflightAgents(d.running_agent_ids ?? [])
        }
      })
      .catch(() => {})
    return () => { cancelled = true }
  }, [conversationID])

  useEffect(() => {
    return subscribeConversationEvents(conversationID, (ev) => {
      wsSeenRef.current = true
      if (ev.kind === 'idle') {
        // Batch fully done — stop the spinner. (Per-turn `done` doesn't, since
        // more stages may follow.) An idle batch has an empty follow-up queue.
        setRunning(false)
        setInflightAgents([])
        setQueuedIDs(new Set())
        liveStartRef.current.clear()
        return
      }
      if (ev.kind === 'promoted') {
        // A queued follow-up just started its own batch. Refetch: the server
        // re-stamped the message to dispatch time and dropped it from
        // queued_message_ids, so it moves from the waiting slot into the
        // settled flow, after the answers it waited behind.
        api.getConversation(conversationID)
          .then((d) => { setMessages(d.messages); setQueuedIDs(new Set(d.queued_message_ids ?? [])) })
          .catch(() => {})
        return
      }
      if (ev.kind === 'done') {
        // One turn finished: drop only ITS live lane and refetch the persisted
        // history (that turn now renders as a settled turn). Other parallel
        // lanes keep streaming.
        const tid = ev.turn_id || ''
        setLive((prev) => prev.filter((e) => (e.turn_id || '') !== tid))
        liveStartRef.current.delete(tid || ev.agent_id || 'default')
        api.getConversation(conversationID)
          .then((d) => {
            setMessages(d.messages)
            setInflightAgents(d.running_agent_ids ?? [])
            setQueuedIDs(new Set(d.queued_message_ids ?? []))
          })
          .catch(() => {})
        onActivity()
        return
      }
      setRunning(true)
      const lane = ev.turn_id || ev.agent_id || 'default'
      if (!liveStartRef.current.has(lane)) liveStartRef.current.set(lane, Date.now())
      setLive((prev) => [...prev, ev])
    })
  }, [conversationID, subscribeConversationEvents, onActivity])

  // Settled history (persisted) collapses per turn: trace folded, conclusion
  // shown. In-flight turns stream live; a parallel stage shows one lane per
  // concurrent turn. Messages still in the follow-up queue are NOT settled
  // history — they wait below the live turns (queuedMsgs) so they can't wedge
  // between a question and its still-streaming answer.
  const turns = useMemo(
    () => groupTurns(
      messages
        .filter((m) => !queuedIDs.has(m.id))
        .map((m, i) => ({ kind: 'msg', data: m, key: `m-${m.id || i}` })),
    ),
    [messages, queuedIDs],
  )
  const queuedMsgs = useMemo(
    () => (queuedIDs.size === 0 ? [] : messages.filter((m) => queuedIDs.has(m.id))),
    [messages, queuedIDs],
  )
  // Live events group into ONE coherent block per in-flight turn, stacked in the
  // single thread. Parallel agents thus each get a block that grows in place —
  // "speaking at the same time" without splitting the view into columns or
  // fragmenting into per-chunk bubbles.
  const liveTurns = useMemo(() => {
    const order: string[] = []
    const byTurn = new Map<string, TaskEvent[]>()
    for (const e of live) {
      const k = e.turn_id || e.agent_id || 'default'
      if (!byTurn.has(k)) { byTurn.set(k, []); order.push(k) }
      byTurn.get(k)!.push(e)
    }
    return order.map((k) => {
      const evs = byTurn.get(k)!
      return {
        key: k,
        agentID: evs.find((e) => e.agent_id)?.agent_id ?? '',
        events: evs,
        startedAt: liveStartRef.current.get(k),
      }
    })
  }, [live])
  // Snapshot agents whose live events haven't arrived yet — each gets a
  // spinner card so a thread opened mid-batch still shows who is working.
  const placeholderAgents = useMemo(() => {
    if (inflightAgents.length === 0) return []
    const liveIDs = new Set(liveTurns.map((t) => t.agentID))
    return inflightAgents.filter((a) => !liveIDs.has(a))
  }, [inflightAgents, liveTurns])
  const hasAny = messages.length + live.length > 0 || running

  useLayoutEffect(() => {
    if (autoScrollRef.current && scrollerRef.current) {
      scrollerRef.current.scrollTop = scrollerRef.current.scrollHeight
    }
  }, [messages.length, live.length])

  const onScroll = () => {
    const el = scrollerRef.current
    if (!el) return
    autoScrollRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80
  }

  // mentionedAgentIDs finds every "@<agent name>" in the text (known agent
  // names, longest-first so multi-word names win) and returns the targeted
  // agent ids in first-appearance order. The @mentions are kept in the message
  // text (so the bubble shows who was addressed); only the ids drive routing.
  // No mentions → empty (routes to the raw/default agent).
  const mentionedAgentIDs = (text: string): string[] => {
    const byLen = [...agents].sort((a, b) => b.name.length - a.name.length)
    const found: { id: string; pos: number }[] = []
    for (const a of byLen) {
      const idx = text.toLowerCase().indexOf('@' + a.name.toLowerCase())
      if (idx >= 0) found.push({ id: a.id, pos: idx })
    }
    return found.sort((x, y) => x.pos - y.pos).map((f) => f.id)
      .filter((id, i, arr) => arr.indexOf(id) === i)
  }

  const mentionQuery = useMemo(() => {
    // Show the picker when the caret sits right after an @token (no
    // whitespace between the @ and the caret) — anywhere in the draft, not
    // just at the end.
    const m = /@(\S*)$/.exec(draft.slice(0, caret))
    return m ? m[1].toLowerCase() : null
  }, [draft, caret])
  const mentionMatches = useMemo(() => {
    if (mentionQuery === null) return []
    return agents.filter((a) => a.name.toLowerCase().startsWith(mentionQuery)).slice(0, 6)
  }, [agents, mentionQuery])

  const pickMention = (a: Agent) => {
    // Complete the @token the caret sits after, splicing mid-draft text back
    // on unchanged, then park the caret right after the inserted mention.
    const m = /@(\S*)$/.exec(draft.slice(0, caret))
    if (!m) return
    const insert = `@${a.name} `
    const newCaret = m.index + insert.length
    setDraft(draft.slice(0, m.index) + insert + draft.slice(caret))
    setCaret(newCaret)
    setShowMentions(false)
    // After React commits the new value; the popup's onMouseDown prevents
    // the focus from ever leaving the textarea.
    requestAnimationFrame(() => {
      composerRef.current?.setSelectionRange(newCaret, newCaret)
    })
  }

  // Where a no-mention message will go — same chain the server resolves
  // (docs/design-docs/2026-07-04-chat-default-routing-design.md), computed
  // from data both sides share so the chip never lies: draft @s → chip pick →
  // sticky target → default agent → only visible agent → assistant (raw).
  const effectiveTargets = useMemo<string[]>(() => {
    const mentions = mentionedAgentIDs(draft)
    if (mentions.length > 0) return mentions
    if (pinnedTarget && agentById.has(pinnedTarget)) return [pinnedTarget]
    const sticky = (usage?.target_agent_ids ?? []).filter((id) => agentById.has(id))
    if (sticky.length > 0) return sticky
    const def = agents.find((a) => a.owned && a.is_default)
    if (def) return [def.id]
    if (agents.length === 1) return [agents[0].id]
    return []
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [draft, pinnedTarget, usage?.target_agent_ids, agents, agentById])

  const send = async () => {
    const files = pendingFiles
    // An attachment-only send gets a stub prompt (the daemon appends the file
    // list to whatever content we pass).
    const raw = draft.trim() || (files.length > 0 ? 'Please look at the attached file(s).' : '')
    if (!raw) return
    const mentions = mentionedAgentIDs(raw)
    // A chip pick acts as an implicit @; otherwise send no target and let the
    // server resolve the same chain the chip displayed.
    const agentIDs = mentions.length > 0
      ? mentions
      : pinnedTarget && agentById.has(pinnedTarget) ? [pinnedTarget] : []
    setDraft('')
    setShowMentions(false)
    setPinnedTarget(null)
    setRunning(true)
    autoScrollRef.current = true
    try {
      // Stage attachments first — the batch dispatch drains the queue and the
      // daemon writes the files into the shared workspace before the turn runs.
      if (files.length > 0) {
        await api.uploadConversationAttachments(conversationID, files)
        setPendingFiles([])
      }
      const res = await api.sendConversationMessage(conversationID, raw, agentIDs)
      // Sent while a batch was running: the server queued it as a follow-up
      // and auto-runs it when the current batch finishes. Tracking the id
      // renders the message as a waiting bubble below the live turns — that
      // IS the queued feedback, so no toast.
      if (res.status === 'queued' && res.message_id) {
        setQueuedIDs((prev) => new Set(prev).add(res.message_id))
      }
      // Reflect the just-sent user message immediately; the WS stream fills the
      // agent's reply.
      api.getConversation(conversationID)
        .then((d) => { setMessages(d.messages); setQueuedIDs(new Set(d.queued_message_ids ?? [])) })
        .catch(() => {})
      onActivity()
    } catch (err) {
      if (err instanceof ApiError && err.code === 'queue_full') {
        setDraft(raw) // nothing was sent — give the text back
        toast.error('Follow-up queue is full — wait for the current turn to finish.')
      } else if (err instanceof ApiError && err.code === 'no_target_agent') {
        setRunning(false)
        toast.error('Mention an agent with @ first.')
      } else if (err instanceof ApiError && err.code === 'runtime_offline') {
        setRunning(false)
        toast.error('Runtime offline — start your daemon.')
      } else {
        setRunning(false)
        toast.error((err as Error)?.message || 'send failed')
      }
    }
  }

  const cancel = async () => {
    // Stop drops the server-side follow-up queue too, so clear the waiting
    // bubbles — the messages stay in history as ordinary (unanswered) rows.
    try { await api.cancelConversation(conversationID); setRunning(false); setInflightAgents([]); setQueuedIDs(new Set()) }
    catch (err) { toast.error((err as Error)?.message || 'cancel failed') }
  }

  // Agent-scoped stop: kills only this agent's in-flight turn (and drops its
  // planned future stages); other agents' turns keep running, so the global
  // spinner state is left alone — the batch's own events settle it.
  const cancelAgent = async (agentID: string) => {
    try {
      await api.cancelConversation(conversationID, agentID)
      setInflightAgents((prev) => prev.filter((a) => a !== agentID))
    } catch (err) { toast.error((err as Error)?.message || 'cancel failed') }
  }

  return (
    <>
      <header className="flex shrink-0 items-center gap-2 border-b border-border px-5 py-3 text-sm text-muted-foreground">
        <Folder className="size-4 shrink-0" />
        <span className="min-w-0 flex-1 truncate font-mono" title={workspace}>{workspace}</span>
        <UsageBadge usage={usage} />
      </header>

      <div ref={scrollerRef} onScroll={onScroll} className="flex-1 overflow-y-auto px-5 py-5">
        {!hasAny ? (
          <p className="py-12 text-center text-sm text-muted-foreground italic">
            say something~ it goes to the agent shown below · <span className="font-mono">@agent</span> to address someone else
          </p>
        ) : (
          <div className="flex flex-col gap-3">
            {/* Settled turns: trace folded, conclusion shown. */}
            {turns.map((b) => (
              b.kind === 'turn'
                ? <TurnBlock key={b.key} trace={b.trace} conclusion={b.conclusion} workdir={workspace || undefined} agentById={agentById} />
                : <ChatBubble key={b.key} entry={b.entry} workdir={workspace || undefined} agentById={agentById} />
            ))}
            {/* In-flight turns: one coherent, growing block each, stacked in the
                single thread. Parallel agents = several blocks growing at once. */}
            {liveTurns.map((t) => (
              <LiveTurn
                key={t.key}
                agentID={t.agentID}
                events={t.events}
                startedAt={t.startedAt}
                workdir={workspace || undefined}
                agentById={agentById}
                // Agent-scoped stop only for named agents; a raw-agent turn is
                // stopped via the conversation-wide Stop (agent_id "" would
                // read as "cancel everything" on the daemon).
                onStop={t.agentID ? () => void cancelAgent(t.agentID) : undefined}
              />
            ))}
            {/* In-flight agents from the load-time snapshot, until their own
                events stream in: header + spinner + stop, no body yet. */}
            {placeholderAgents.map((a) => (
              <LiveTurn
                key={`ph-${a || 'raw'}`}
                agentID={a}
                events={[]}
                workdir={workspace || undefined}
                agentById={agentById}
                onStop={a ? () => void cancelAgent(a) : undefined}
              />
            ))}
            {running && liveTurns.length === 0 && placeholderAgents.length === 0 && (
              <div className="flex items-center gap-2.5">
                <div className="size-4 shrink-0 animate-spin rounded-full border-2 border-muted border-t-foreground" />
                <p className="text-sm text-muted-foreground italic">working on it…</p>
              </div>
            )}
            {/* Queued follow-ups: sent mid-batch, waiting their turn. Rendered
                BELOW the streaming turns (they run after them) as the same
                user bubble, dimmed and pulsing — the waiting affordance
                itself, so no toast and no wedge into the streaming output. */}
            {queuedMsgs.map((m) => (
              <div key={`q-${m.id}`} className="flex animate-pulse flex-col items-end gap-1 opacity-70">
                <ChatBubble entry={{ kind: 'msg', data: m, key: `q-${m.id}` }} workdir={workspace || undefined} agentById={agentById} />
                <span className="flex items-center gap-1 text-xs text-muted-foreground">
                  <Clock className="size-3 shrink-0" /> 排队中 — 等当前回合结束
                </span>
              </div>
            ))}
          </div>
        )}
      </div>

      <div className="relative shrink-0 px-5 pb-4 pt-2">
        {/* Routing target picker (chip click) */}
        {showTargetPicker && agents.length > 0 && (
          <div className="absolute bottom-full left-5 mb-1 w-64 overflow-hidden rounded border border-border bg-popover shadow-[2px_2px_0_var(--border)]">
            {agents.map((a) => (
              <button
                key={a.id}
                onMouseDown={(ev) => {
                  ev.preventDefault()
                  setPinnedTarget(a.id)
                  setShowTargetPicker(false)
                }}
                className={cn(
                  'flex w-full items-center gap-2 px-3 py-2 text-left hover:bg-accent',
                  effectiveTargets.length === 1 && effectiveTargets[0] === a.id && 'bg-accent',
                )}
              >
                <AgentAvatar name={a.name} seed={a.id} size={20} />
                <span className="min-w-0 flex-1">
                  <span className="flex items-center gap-1.5">
                    <span className="truncate text-sm font-bold">{a.name}</span>
                    <HarnessBadge harness={a.harness} />
                  </span>
                  {a.description && <span className="line-clamp-1 text-xs text-muted-foreground">{a.description}</span>}
                </span>
              </button>
            ))}
          </div>
        )}
        {/* @-mention suggestions */}
        {showMentions && mentionMatches.length > 0 && (
          <div className="absolute bottom-full left-5 mb-1 w-64 overflow-hidden rounded border border-border bg-popover shadow-[2px_2px_0_var(--border)]">
            {mentionMatches.map((a, i) => (
              <button
                key={a.id}
                onMouseDown={(ev) => { ev.preventDefault(); pickMention(a) }}
                onMouseEnter={() => setMentionIndex(i)}
                className={cn(
                  'flex w-full flex-col items-start gap-0.5 px-3 py-2 text-left',
                  i === mentionIndex ? 'bg-accent' : 'hover:bg-accent',
                )}
              >
                <span className="flex items-center gap-1.5">
                  <span className="text-sm font-bold">@{a.name}</span>
                  <HarnessBadge harness={a.harness} />
                </span>
                {a.description && <span className="line-clamp-1 text-xs text-muted-foreground">{a.description}</span>}
              </button>
            ))}
          </div>
        )}
        <div className="flex gap-2">
          {/* One quiet container: chips + textarea + tools row, no inner boxes.
              The bottom row holds attach, the routing indicator (where a
              no-mention message goes — plain text, click to switch) and send. */}
          <div
            onDragOver={(e) => e.preventDefault()}
            onDrop={onDropFiles}
            className="min-w-0 flex-1 rounded-xl border border-border bg-card px-3 pb-2 pt-2.5 transition-colors focus-within:border-foreground/40"
          >
            <AttachChips files={pendingFiles} onRemove={removeFile} />
            <Textarea
              ref={composerRef}
              value={draft}
              onChange={(e) => {
                setDraft(e.target.value)
                setCaret(e.target.selectionStart ?? e.target.value.length)
                setShowMentions(true)
                setMentionIndex(0)
              }}
              // Clicks and arrow-key moves reposition the caret without an
              // onChange; track them so the mention query follows the caret.
              onSelect={(e) => setCaret(e.currentTarget.selectionStart ?? 0)}
              onPaste={onPasteFiles}
              onKeyDown={(e) => {
                const popupOpen = showMentions && mentionMatches.length > 0
                if (e.key === 'Escape') { setShowMentions(false); setShowTargetPicker(false); return }
                if (popupOpen && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
                  e.preventDefault()
                  const n = mentionMatches.length
                  setMentionIndex((i) => (e.key === 'ArrowDown' ? (i + 1) % n : (i - 1 + n) % n))
                  return
                }
                // Enter (or Tab) picks the highlighted agent when the popup is open.
                if (popupOpen && (e.key === 'Enter' || e.key === 'Tab')) {
                  e.preventDefault()
                  pickMention(mentionMatches[mentionIndex] ?? mentionMatches[0])
                  return
                }
                if (e.key === 'Enter' && !e.shiftKey) {
                  e.preventDefault()
                  void send()
                }
              }}
              placeholder="@agent do something… ↵"
              className="min-h-[44px] resize-none rounded-none border-0 bg-transparent p-0 text-base shadow-none focus-visible:border-0 focus-visible:ring-0 dark:bg-transparent"
            />
            <div className="mt-1.5 flex items-center gap-1">
              <input
                ref={fileInputRef}
                type="file"
                multiple
                className="hidden"
                onChange={(e) => {
                  addFiles(e.target.files)
                  e.target.value = '' // allow re-picking the same file
                }}
              />
              <button
                type="button"
                onClick={() => fileInputRef.current?.click()}
                title="Attach files (or paste / drop)"
                aria-label="Attach files"
                className="rounded-md p-1.5 text-muted-foreground hover:bg-muted hover:text-foreground"
              >
                <Paperclip className="size-4" />
              </button>
              <button
                type="button"
                onClick={() => setShowTargetPicker((v) => !v)}
                title={
                  effectiveTargets.length === 0
                    ? 'No agent yet — this chat talks to a plain assistant session. Click to pick an agent.'
                    : 'This message goes to the shown agent(s) — click to switch, or @mention in the text.'
                }
                className="inline-flex min-w-0 items-center gap-1.5 rounded-md px-1.5 py-1 text-xs text-muted-foreground hover:bg-muted hover:text-foreground"
              >
                <span>→</span>
                {effectiveTargets.length === 0 ? (
                  <span>assistant</span>
                ) : effectiveTargets.length === 1 ? (
                  <>
                    <AgentAvatar
                      name={agentById.get(effectiveTargets[0])?.name || '?'}
                      seed={effectiveTargets[0]}
                      size={14}
                    />
                    <span className="max-w-32 truncate">{agentById.get(effectiveTargets[0])?.name}</span>
                  </>
                ) : (
                  <span>{effectiveTargets.length} agents</span>
                )}
              </button>
              <div className="flex-1" />
              {running && (
                <button
                  type="button"
                  onClick={cancel}
                  title="Stop the whole conversation (all agents + queued follow-ups)"
                  className="rounded-md px-2.5 py-1.5 text-xs font-bold text-destructive hover:bg-destructive/10"
                >
                  Stop
                </button>
              )}
              <button
                type="button"
                onClick={send}
                disabled={!draft.trim() && pendingFiles.length === 0}
                aria-label="Send"
                title={running ? 'Sends as a follow-up — runs when the current turn finishes' : 'Send'}
                className="rounded-lg bg-primary p-2 text-primary-foreground transition-opacity hover:opacity-90 disabled:opacity-40"
              >
                <Send className="size-4" />
              </button>
            </div>
          </div>
        </div>
      </div>
    </>
  )
}

// ChatBubble renders one transcript entry. Multi-agent attribution: an agent
// reply shows the authoring agent's name so a thread with several agents reads
// clearly. Tool calls collapse to a compact one-liner via the shared classifier.
function ChatBubble({ entry, workdir, agentById, hideAuthor }: {
  entry: Entry
  workdir?: string
  agentById: Map<string, Agent>
  // Suppress the agent author header (used inside a TurnBlock, where the turn
  // title already shows the agent).
  hideAuthor?: boolean
}) {
  const msg = entry.kind === 'msg' ? entry.data : null
  const role = msg ? msg.role : (entry.data.kind === 'error' ? 'system' : 'agent')
  const kind = entry.data.kind
  const content = entry.data.content || ''
  const name = entry.data.name
  const agentNames = Array.from(agentById.values()).map((a) => a.name)

  if (role === 'user') {
    const atts = attachmentsOf(msg?.meta)
    // Mirror the agent turn header: user rows show their persisted send time
    // (right-aligned above the bubble) so both sides of the thread carry one.
    const sentAt = startedAtLabel(msg?.created_at)
    return (
      <div className="max-w-[80%] self-end">
        {sentAt && (
          <div className="mb-0.5 text-right text-[11px] text-muted-foreground/70" title={`发送于 ${sentAt}`}>
            {sentAt}
          </div>
        )}
        <div className="whitespace-pre-wrap break-words rounded-lg bg-accent px-3.5 py-2 text-sm leading-relaxed">
          {highlightMentions(content, agentNames)}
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

  // Dispatcher allocation note (how a multi-agent request was divided).
  if (kind === 'plan') {
    if (!content) return null
    return (
      <details className="max-w-[90%]">
        <summary className="cursor-pointer select-none text-xs font-bold text-muted-foreground/80">
          📋 分配方案
        </summary>
        <pre className="mt-1 whitespace-pre-wrap rounded border border-dashed border-border bg-muted/40 px-3 py-2 text-xs text-muted-foreground">{highlightMentions(content, agentNames)}</pre>
      </details>
    )
  }

  if (kind === 'tool_use') {
    const cls = classifyTool(name, entry.data.meta)
    return (
      <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
        <span className="font-bold">{cls.label}</span>
        {cls.detail && <span className="truncate font-mono">{cls.detail}</span>}
      </div>
    )
  }
  // Tool results are raw output (file dumps, command output) — a 3-line
  // preview carries no signal in a transcript. The tool_use row above it
  // (label + target) is the meaningful trace; drop the result body.
  if (kind === 'tool_result') return null

  if (role === 'system' || kind === 'error') {
    return (
      <div className="max-w-[90%]">
        <p className="mb-1 text-sm font-bold text-destructive">Error!</p>
        <div className="whitespace-pre-wrap rounded border-2 border-destructive/40 bg-destructive/5 px-3 py-2 text-sm text-destructive">
          {content}
        </div>
      </div>
    )
  }

  if (kind === 'thinking') {
    if (!content) return null
    return <p className="max-w-[90%] whitespace-pre-wrap text-sm italic text-muted-foreground/70">{content}</p>
  }

  // Agent text. Attribute to the authoring agent: persisted rows carry
  // author_agent_id; live streaming events carry agent_id (daemon-stamped) so
  // the name shows while the turn is still running.
  const authorID = msg?.author_agent_id || (entry.kind === 'live' ? entry.data.agent_id : undefined)
  const author = authorID ? agentById.get(authorID) : undefined
  if (!content) return null
  return (
    <div className="group/response max-w-[90%]">
      {author && !hideAuthor && (
        <div className="mb-1 flex items-center gap-1.5">
          <AgentAvatar name={author.name} seed={author.id} size={18} />
          <span className="text-xs font-bold text-foreground/70">{author.name}</span>
        </div>
      )}
      <div className="relative rounded-lg border border-border/60 bg-card px-3.5 py-2 pr-9 text-sm leading-relaxed text-foreground">
        <Markdown workdir={workdir}>{content}</Markdown>
        <CopyTextButton text={content} className="absolute right-1.5 top-1.5 opacity-50 group-hover/response:opacity-100 focus-visible:opacity-100" />
      </div>
    </div>
  )
}

// --- transcript grouping ---
// A run of tool_use/tool_result rows collapses into one foldable summary so a
// long agent run reads as "12 steps · Edited file ×3" instead of a wall of bare
// "Read"/"tool" lines (the messy stack we want to avoid).

// Tool-run folding (summary headline + collapsible details) is shared with
// ChatPane — see components/transcript.tsx.

// --- turn grouping (settled history) ---
// An agent turn = a run of consecutive rows by the same agent author. We show
// only its FINAL text (the conclusion) and fold everything before it — the
// intermediate "let me look at X" narration + tool steps — into a collapsible
// "trace". User/plan/error rows pass through as standalone blocks.
type Block =
  | { kind: 'entry'; entry: Entry; key: string }
  | { kind: 'turn'; trace: Entry[]; conclusion: Entry | null; key: string }

function isAgentRow(e: Entry): boolean {
  const role = e.kind === 'msg' ? e.data.role : (e.data.kind === 'error' ? 'system' : 'agent')
  return role === 'agent'
}
function authorOf(e: Entry): string {
  return e.kind === 'msg' ? (e.data.author_agent_id || '') : (e.data.agent_id || '')
}
// Bucket key for one agent row: its turn when recorded, else its author.
// Persisted turn ids split back-to-back turns of the SAME agent — author-only
// bucketing merged them into one block and folded the earlier answer into the
// trace. (Follow-ups persisted before the promotion re-stamp existed still sit
// in enqueue order — user A, user B, answer A, answer B — so this matters for
// legacy rows too.) Rows from before the turn_id column keep the author
// fallback.
function turnKeyOf(e: Entry): string {
  const tid = e.data.turn_id
  return tid ? `t:${tid}` : `a:${authorOf(e)}`
}

function groupTurns(entries: Entry[]): Block[] {
  const out: Block[] = []
  let i = 0
  while (i < entries.length) {
    const e = entries[i]
    if (!isAgentRow(e)) { out.push({ kind: 'entry', entry: e, key: e.key }); i++; continue }
    // A dispatch batch = the whole run of agent rows up to the next non-agent
    // row. Parallel agents persist their rows interleaved, so grouping by
    // consecutive author would shatter the batch into ping-pong fragments.
    // Instead bucket the batch by turn (author for legacy rows, first-
    // appearance order) and emit ONE block per turn — cross-agent chronology
    // is noise for independent parallel work, and this matches the live
    // per-agent cards.
    const buckets = new Map<string, Entry[]>()
    while (i < entries.length && isAgentRow(entries[i])) {
      const k = turnKeyOf(entries[i])
      const bucket = buckets.get(k)
      if (bucket) bucket.push(entries[i])
      else buckets.set(k, [entries[i]])
      i++
    }
    for (const turn of buckets.values()) {
      // Conclusion = the last non-empty text row; everything else is the trace.
      let ci = -1
      for (let k = turn.length - 1; k >= 0; k--) {
        if (turn[k].data.kind === 'text' && (turn[k].data.content || '')) { ci = k; break }
      }
      out.push({
        kind: 'turn',
        conclusion: ci >= 0 ? turn[ci] : null,
        trace: turn.filter((_, k) => k !== ci),
        key: `turn-${turn[0].key}`,
      })
    }
  }
  return out
}

// TurnBlock renders one settled turn as a collapsible unit: the agent header
// (avatar + name) is the fold toggle; inside are the collapsed "trace"
// (intermediate narration + tool steps) and the final answer. Default open so
// the answer shows; click the header to fold the whole turn to just the agent.
function TurnBlock({ trace, conclusion, workdir, agentById }: {
  trace: Entry[]; conclusion: Entry | null; workdir?: string; agentById: Map<string, Agent>
}) {
  // Milestone headline ("trace · 12 steps · Edited file ×3") so the folded row
  // says what the agent did, not just how many steps it took.
  const { steps, milestones } = summarizeTools(trace)
  const traceLabel = steps > 0
    ? `trace · ${steps} ${steps === 1 ? 'step' : 'steps'}${milestones.length ? ' · ' + milestones.slice(0, 3).join(' · ') : ''}`
    : 'trace'
  const authorID = conclusion ? authorOf(conclusion) : (trace[0] ? authorOf(trace[0]) : '')
  const author = authorID ? agentById.get(authorID) : undefined
  // Turn start time = the first persisted row's created_at (trace rows precede
  // the conclusion; a trace-less turn starts at its conclusion).
  const firstRow = trace[0] ?? conclusion
  const startedAt = firstRow?.kind === 'msg' ? startedAtLabel(firstRow.data.created_at) : ''
  return (
    <details open className="max-w-[95%]">
      <summary className="mb-1 flex cursor-pointer select-none items-center gap-1.5">
        {author
          ? <><AgentAvatar name={author.name} seed={author.id} size={18} /><span className="text-xs font-bold text-foreground/70">{author.name}</span></>
          : <span className="text-xs font-bold text-foreground/70">assistant</span>}
        {startedAt && (
          <span className="text-[11px] font-normal text-muted-foreground/70" title={`开始于 ${startedAt}`}>
            {startedAt}
          </span>
        )}
      </summary>
      <div className="flex flex-col gap-2 pl-1">
        {trace.length > 0 && (
          <details className="max-w-full">
            <summary className="flex cursor-pointer select-none items-center gap-1.5 text-xs text-muted-foreground/70 hover:text-muted-foreground">
              <Wrench className="size-3.5 shrink-0" />
              <span className="truncate">{traceLabel}</span>
            </summary>
            <div className="mt-2 flex flex-col gap-2 border-l-2 border-dashed border-border pl-3">
              {trace.map((e) => <ChatBubble key={e.key} entry={e} workdir={workdir} agentById={agentById} hideAuthor />)}
            </div>
          </details>
        )}
        {conclusion && <ChatBubble entry={conclusion} workdir={workdir} agentById={agentById} hideAuthor />}
      </div>
    </details>
  )
}

// LiveTurn renders one in-flight turn as a single coherent block: the agent's
// avatar once at top, all tool activity folded into one summary row, and every
// text chunk coalesced into one bubble that grows as the turn streams. Stacking
// several of these = parallel agents visibly working at the same time, without
// columns or per-chunk fragmentation.
function LiveTurn({ agentID, events, startedAt, workdir, agentById, onStop }: {
  agentID: string; events: TaskEvent[]; startedAt?: number; workdir?: string; agentById: Map<string, Agent>
  // Present = this turn can be stopped on its own (agent-scoped cancel).
  onStop?: () => void
}) {
  const agent = agentID ? agentById.get(agentID) : undefined
  // Show the start time from the first streamed event on (local wall clock —
  // the settled TurnBlock swaps in the persisted created_at after `done`).
  const startedLabel = startedAt ? startedAtLabel(new Date(startedAt).toISOString()) : ''
  const toolItems: Entry[] = []
  const textParts: string[] = []
  let errored = ''
  events.forEach((e, i) => {
    if (e.kind === 'tool_use' || e.kind === 'tool_result') toolItems.push({ kind: 'live', data: e, key: `lt-${i}` })
    else if (e.kind === 'text' && e.content) textParts.push(e.content)
    else if (e.kind === 'error' && e.content) errored = e.content
  })
  const text = textParts.join('\n')
  return (
    <div className="flex flex-col gap-2 rounded-lg border border-border/60 bg-card/40 p-2.5">
      <div className="flex items-center gap-1.5">
        {agent
          ? <><AgentAvatar name={agent.name} seed={agent.id} size={18} /><span className="text-xs font-bold text-foreground/70">{agent.name}</span></>
          : <span className="text-xs font-bold text-foreground/70">assistant</span>}
        {startedLabel && (
          <span className="text-[11px] text-muted-foreground/70" title={`开始于 ${startedLabel}`}>
            {startedLabel}
          </span>
        )}
        <div className="ml-auto flex items-center gap-1">
          {onStop && (
            <button
              type="button"
              onClick={onStop}
              title={`Stop ${agent?.name ?? 'this agent'} (other agents keep running)`}
              aria-label={`Stop ${agent?.name ?? 'this agent'}`}
              className="rounded p-1 text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
            >
              <Square className="size-3 fill-current" />
            </button>
          )}
          <div className="size-3 shrink-0 animate-spin rounded-full border-2 border-muted border-t-foreground" />
        </div>
      </div>
      {toolItems.length > 0 && (
        <ToolFold items={toolItems}>
          {toolItems.map((e) => <ChatBubble key={e.key} entry={e} workdir={workdir} agentById={agentById} />)}
        </ToolFold>
      )}
      {text && (
        <div className="group/response relative rounded-lg border border-border/60 bg-card px-3.5 py-2 pr-9 text-sm leading-relaxed text-foreground">
          <Markdown workdir={workdir}>{text}</Markdown>
          <CopyTextButton text={text} className="absolute right-1.5 top-1.5 opacity-50 group-hover/response:opacity-100 focus-visible:opacity-100" />
        </div>
      )}
      {errored && (
        <div className="whitespace-pre-wrap rounded border-2 border-destructive/40 bg-destructive/5 px-3 py-2 text-sm text-destructive">{errored}</div>
      )}
    </div>
  )
}

// startedAtLabel renders a conversation's start time as an absolute local
// timestamp — "07-16 14:30" (year included when it isn't this year). SQLite
// stores "YYYY-MM-DD HH:MM:SS" in UTC without a zone marker, so normalize
// the same way lib/time does before parsing.
function startedAtLabel(iso: string | undefined | null): string {
  if (!iso) return ''
  const normalized = /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(\.\d+)?$/.test(iso)
    ? iso.replace(' ', 'T') + 'Z'
    : iso
  const t = new Date(normalized)
  if (Number.isNaN(t.getTime())) return ''
  const pad = (n: number) => String(n).padStart(2, '0')
  const md = `${pad(t.getMonth() + 1)}-${pad(t.getDate())} ${pad(t.getHours())}:${pad(t.getMinutes())}`
  return t.getFullYear() === new Date().getFullYear() ? md : `${t.getFullYear()}-${md}`
}

// UsageBadge shows the conversation's cumulative cost + tokens (summed across
// all agents/turns). It updates as conversation_update frames arrive after each
// turn. Hidden until there's something to show.
function UsageBadge({ usage }: { usage?: Conversation }) {
  if (!usage) return null
  const tokens = (usage.input_tokens ?? 0) + (usage.output_tokens ?? 0)
  const cost = usage.cost_usd ?? 0
  if (!tokens && !cost) return null
  return (
    <span className="flex shrink-0 items-center gap-2 text-xs">
      <span className="flex items-center gap-1">
        <Coins className="size-3.5" />
        {formatTokens(tokens)} tokens
      </span>
      {cost > 0 && <span className="font-bold text-foreground">${cost.toFixed(cost < 0.01 ? 4 : 2)}</span>}
    </span>
  )
}

// highlightMentions renders text with `@<known agent name>` spans styled, so
// mentions stand out in user messages and the plan note. Longest names first
// so multi-word names win; original casing is preserved.
function highlightMentions(text: string, names: string[]) {
  if (!names.length || !text) return text
  const sorted = [...names].sort((a, b) => b.length - a.length)
  const nodes: Array<string | JSX.Element> = []
  let buf = ''
  let i = 0
  const flush = () => { if (buf) { nodes.push(buf); buf = '' } }
  while (i < text.length) {
    if (text[i] === '@') {
      const rest = text.slice(i + 1)
      const hit = sorted.find((n) => rest.toLowerCase().startsWith(n.toLowerCase()))
      if (hit) {
        flush()
        nodes.push(
          <span key={i} className="font-semibold text-primary">@{text.slice(i + 1, i + 1 + hit.length)}</span>,
        )
        i += 1 + hit.length
        continue
      }
    }
    buf += text[i]
    i++
  }
  flush()
  return nodes
}

function baseName(p: string): string {
  const trimmed = p.replace(/\/+$/, '')
  const i = trimmed.lastIndexOf('/')
  return (i >= 0 ? trimmed.slice(i + 1) : trimmed) || p
}

// CreateConversationDialog has no title field — the chat is named after its
// workspace folder. The workspace is chosen by browsing the daemon's allowed
// directories (api.listRuntimeDir) rather than typed by hand.
function CreateConversationDialog({ open, runtimeID, onClose, onCreated }: {
  open: boolean
  runtimeID: string
  onClose: () => void
  onCreated: (id: string) => void
}) {
  // inputValue = what the user typed / selected; path = debounced value driving the listing.
  const [inputValue, setInputValue] = useState('')
  const [path, setPath] = useState('')
  const [roots, setRoots] = useState<string[]>([])
  const [entries, setEntries] = useState<{ name: string; is_dir: boolean }[]>([])
  const [listErr, setListErr] = useState('')
  const [loading, setLoading] = useState(false)
  const [creating, setCreating] = useState(false)
  const [picking, setPicking] = useState(false)

  useEffect(() => { if (open) { setInputValue(''); setPath(''); setCreating(false) } }, [open])

  // Debounce typed input → listing path to avoid hammering the API on every keystroke.
  useEffect(() => {
    const t = setTimeout(() => setPath(inputValue), 350)
    return () => clearTimeout(t)
  }, [inputValue])

  // Navigate to a directory (from browser clicks) — update input and listing immediately.
  const navigateTo = (p: string) => { setInputValue(p); setPath(p) }

  // Open the OS-native folder picker (desktop only). Falls back silently to the
  // in-app browser when no native picker is available (headless / browser).
  const browseNative = async () => {
    setPicking(true)
    try {
      const r = await api.pickDirectory()
      if (r.available && r.path) navigateTo(r.path)
    } catch (err) {
      toast.error((err as Error)?.message || 'picker failed')
    } finally {
      setPicking(false)
    }
  }

  // List whenever the browsed path (or runtime) changes.
  useEffect(() => {
    if (!open || !runtimeID) return
    let cancelled = false
    setLoading(true); setListErr('')
    api.listRuntimeDir(runtimeID, path)
      .then((r) => {
        if (cancelled) return
        setRoots(r.roots ?? [])
        setEntries((r.entries ?? []).filter((e) => e.is_dir))
        if (r.error) setListErr(r.error)
      })
      .catch((e) => { if (!cancelled) setListErr((e as Error)?.message || 'list failed') })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [open, runtimeID, path])

  const parent = (p: string) => {
    const t = p.replace(/\/+$/, '')
    const i = t.lastIndexOf('/')
    return i > 0 ? t.slice(0, i) : ''
  }
  const join = (dir: string, name: string) => (dir ? `${dir.replace(/\/+$/, '')}/${name}` : name)

  const create = async () => {
    if (!inputValue) return
    setCreating(true)
    try {
      const { id } = await api.createConversation({ workspace_path: inputValue })
      onCreated(id)
    } catch (err) {
      if (err instanceof ApiError && err.code === 'runtime_offline') {
        toast.error('Runtime offline — start your daemon first.')
      } else if (err instanceof ApiError && err.code === 'workspace_rejected') {
        toast.error(`Workspace rejected: ${err.detail || 'not allowed'}`)
      } else {
        toast.error((err as Error)?.message || 'create failed')
      }
      setCreating(false)
    }
  }

  const atRoots = path === ''

  return (
    <Dialog open={open} onOpenChange={(o) => !o && !creating && onClose()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>New chat</DialogTitle>
          <DialogDescription>
            Pick a working directory the agents will share. It can be a real project — agents
            collaborate through its files, but their plugins stay isolated and the directory's own
            config is never modified.
          </DialogDescription>
        </DialogHeader>

        <div className="min-w-0 space-y-2">
          <label className="block text-sm font-bold">Workspace directory</label>
          {!runtimeID ? (
            <p className="text-xs text-destructive">No runtime online — start your daemon first.</p>
          ) : (
            <>
              {/* Path input — primary interaction. Browse button works on desktop. */}
              <div className="flex items-center gap-2">
                <input
                  autoFocus
                  className="min-w-0 flex-1 rounded border border-border bg-accent px-3 py-2 font-mono text-sm outline-none focus:border-brand"
                  placeholder="Type an absolute path, e.g. /Users/you/project"
                  value={inputValue}
                  onChange={(e) => setInputValue(e.target.value)}
                  onKeyDown={(e) => e.key === 'Enter' && inputValue && create()}
                />
                <Button variant="outline" className="shrink-0 border-border" onClick={browseNative} disabled={picking}>
                  <FolderOpen className="size-4" />
                  {picking ? 'Opening…' : 'Browse…'}
                </Button>
              </div>

              {/* Browser */}
              <div className="max-h-56 min-w-0 overflow-y-auto rounded border border-border">
                {!atRoots && (
                  <button
                    onClick={() => navigateTo(parent(path))}
                    className="flex w-full items-center gap-2 border-b border-border/60 px-3 py-1.5 text-left text-sm hover:bg-accent"
                  >
                    <ChevronLeft className="size-4" /> ..
                  </button>
                )}
                {loading ? (
                  <p className="px-3 py-3 text-sm text-muted-foreground italic">loading…</p>
                ) : atRoots ? (
                  roots.length === 0
                    ? <p className="px-3 py-3 text-sm text-muted-foreground italic">no roots — type a path above</p>
                    : roots.map((r) => (
                        <button key={r} onClick={() => navigateTo(r)} className="flex w-full min-w-0 items-center gap-2 px-3 py-1.5 text-left text-sm hover:bg-accent">
                          <Folder className="size-4 shrink-0 text-brand" /> <span className="min-w-0 truncate font-mono">{r}</span>
                        </button>
                      ))
                ) : entries.length === 0 ? (
                  <p className="px-3 py-3 text-sm text-muted-foreground italic">no subfolders — this directory can be used</p>
                ) : (
                  entries.map((e) => (
                    <button key={e.name} onClick={() => navigateTo(join(path, e.name))} className="flex w-full min-w-0 items-center gap-2 px-3 py-1.5 text-left text-sm hover:bg-accent">
                      <Folder className="size-4 shrink-0 text-brand" /> <span className="min-w-0 truncate">{e.name}</span>
                    </button>
                  ))
                )}
              </div>
              {listErr && <p className="text-xs text-destructive">{listErr}</p>}
            </>
          )}
        </div>

        <DialogFooter>
          <Button variant="secondary" onClick={onClose} disabled={creating}>Cancel</Button>
          <Button onClick={create} disabled={creating || !inputValue || !runtimeID}>
            <Plus className="size-4" />
            {creating ? 'Creating…' : 'Create'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
