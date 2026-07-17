import { useState } from 'react'
import { Plus, LayoutGrid, List, ListFilter, Check, ChevronDown, User, Users } from 'lucide-react'
import {
  DndContext,
  DragOverlay,
  PointerSensor,
  useSensor,
  useSensors,
  type DragStartEvent,
  type DragEndEvent,
} from '@dnd-kit/core'
import { toast } from 'sonner'
import { api, type Agent, type Me, type Task, type TeamMember } from '../api/client'
import { AgentAvatar } from './AgentAvatar'
import { TaskCard } from './TaskCard'
import { DroppableColumn } from './DroppableColumn'
import { DraggableCard } from './DraggableCard'
import { TaskListView } from './TaskListView'
import { BatchActions } from './BatchActions'
import { STATUS_CONFIG, STATUS_ORDER, type TaskStatus } from '../lib/status'
import { Button, buttonVariants } from '@/components/ui/button'
import {
  DropdownMenu, DropdownMenuTrigger, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator,
} from '@/components/ui/dropdown-menu'
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { ModeTabs } from './ModeTabs'
import { cn } from '../lib/utils'

interface Props {
  tasks: Task[]
  agents: Agent[]
  me: Me
  // Member scope (lifted to Dashboard): 'me' | 'all' | user id. Tasks
  // owned by someone else render read-only: no drag, no select, no batch.
  members: TeamMember[]
  memberFilter: string
  onMemberFilter: (v: string) => void
  selectedID: string | null
  onSelect: (id: string) => void
  onCreateTask: () => void
  onChanged: () => void
  // Global agent filter (lifted to Dashboard). null = all agents.
  agentFilter: string | null
  onAgentFilter: (id: string | null) => void
  // Chat mode (desktop-only): when enabled, the header shows a Tasks ⇄ Chat
  // switch in place of the plain title. onOpenChat switches to chat mode.
  chatEnabled?: boolean
  onOpenChat?: () => void
}

type ViewMode = 'board' | 'list'

const VIEW_KEY = 'ot.boardView.v1'
// v2: stores only explicit user toggles, not every column. Columns the user
// hasn't touched follow the live "empty → collapsed" rule reactively.
const COLS_KEY = 'ot.boardColumns.v2'

function readView(): ViewMode {
  try { return (localStorage.getItem(VIEW_KEY) as ViewMode) || 'board' } catch { return 'board' }
}

/** User's explicit expand/collapse choices, keyed by status. Absent = auto. */
type ColOverrides = Partial<Record<TaskStatus, boolean>>

function readColOverrides(): ColOverrides {
  try {
    const raw = localStorage.getItem(COLS_KEY)
    if (raw) return JSON.parse(raw)
  } catch { /* ignore */ }
  return {}
}

/** Valid drag transitions */
const VALID_TRANSITIONS: Record<string, string> = {
  'todo→running': 'start',
  'review→done': 'complete',
}

/** Empty-column placeholders: drop targets explain the gesture, the rest stay quiet. */
const EMPTY_HINT: Record<TaskStatus, string> = {
  todo: 'nothing here~',
  running: 'drag a todo task here to start it',
  review: 'finished runs land here',
  done: 'drag from review to complete',
  failed: '', // failed shares the running column
}

/** Display name for a member. Dev-login users get auto-named
 *  "dev (email@x)" — strip the parenthesised email (it renders on its
 *  own line in the menu) so the label stays short. */
function memberLabel(m?: { name?: string; email: string } | null): string {
  if (!m) return 'Member'
  const name = (m.name || '').replace(`(${m.email})`, '').trim()
  return name || m.email
}

function canDrag(task: Task): boolean {
  if (task.status === 'todo') return !!task.assigned_agent_id
  if (task.status === 'review') return true
  return false
}

export function TaskBoardPane({ tasks, agents, me, members, memberFilter, onMemberFilter, selectedID, onSelect, onCreateTask, onChanged, agentFilter, onAgentFilter, chatEnabled, onOpenChat }: Props) {
  const agentsByID = new Map(agents.map((a) => [a.id, a]))
  const filterAgent = agentFilter ? agentsByID.get(agentFilter) : null

  // A task belongs to its reviewer (the member who runs + acts on it), not its
  // creator. Editability and the board chip key off the reviewer; it falls back
  // to the creator when unset.
  const reviewerOf = (t: Task) => t.reviewer_id || t.user_id || me.id
  const isMine = (t: Task) => reviewerOf(t) === me.id
  // The reviewer can act on a task; the admin can act on anyone's. isMine stays
  // ownership-only (drives the owner chip label below).
  const canEdit = (t: Task) => isMine(t) || !!me.is_admin
  const showOwner = memberFilter !== 'me'
  const ownerOf = (t: Task) =>
    showOwner
      ? {
          id: reviewerOf(t),
          name: isMine(t) ? me.name || me.email : t.reviewer_name || t.reviewer_email || 'unknown',
        }
      : undefined
  const filterMember = members.find((m) => m.id === memberFilter)
  const [activeTask, setActiveTask] = useState<Task | null>(null)
  const [viewMode, setViewMode] = useState<ViewMode>(readView)

  // Multi-select: entered by ticking a column's select-all checkbox or a
  // card. Select mode is simply "something is selected" — while active,
  // cards show checkboxes, clicking toggles selection, drag is disabled,
  // and the batch-action bar appears.
  const [selectedIDs, setSelectedIDs] = useState<Set<string>>(new Set())
  const [busy, setBusy] = useState(false)
  const [showDelete, setShowDelete] = useState(false)
  const [deleteIDs, setDeleteIDs] = useState<string[]>([])
  const [showArchive, setShowArchive] = useState(false)
  const [archiveIDs, setArchiveIDs] = useState<string[]>([])
  const selectMode = selectedIDs.size > 0

  const clearSelection = () => setSelectedIDs(new Set())

  const toggleSelect = (id: string) => {
    setSelectedIDs((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  // Bulk add/remove — used by the per-column / per-group "select all".
  const toggleMany = (ids: string[], select: boolean) => {
    setSelectedIDs((prev) => {
      const next = new Set(prev)
      for (const id of ids) {
        if (select) next.add(id)
        else next.delete(id)
      }
      return next
    })
  }

  const runBatch = async (
    ids: string[],
    call: (ids: string[]) => Promise<{ failed: number; results: unknown[] }>,
    verb: string,
  ) => {
    if (ids.length === 0 || busy) return
    setBusy(true)
    try {
      const res = await call(ids)
      const ok = res.results.length - res.failed
      if (res.failed > 0) toast.warning(`${verb} ${ok}, ${res.failed} failed`)
      else toast.success(`${verb} ${ok} task${ok === 1 ? '' : 's'}`)
      clearSelection()
      onChanged()
    } catch (err) {
      toast.error((err as Error)?.message || `Batch ${verb.toLowerCase()} failed`)
    } finally {
      setBusy(false)
    }
  }

  // Per-column/group action runners (passed down to BatchActions). Archive
  // and delete both route through a confirmation dialog holding the target
  // ids — archive is destructive too (chat history purged, workspace removed).
  const doComplete = (ids: string[]) => runBatch(ids, api.completeTasks, 'Completed')
  const requestArchive = (ids: string[]) => { setArchiveIDs(ids); setShowArchive(true) }
  const requestDelete = (ids: string[]) => { setDeleteIDs(ids); setShowDelete(true) }

  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 8 } }),
  )

  const grouped = STATUS_ORDER.map((status) => {
    const rows = status === 'running'
      ? tasks
          .filter((t) => t.status === 'running' || t.status === 'failed')
          .sort((a, b) => (a.status === 'failed' ? -1 : 0) - (b.status === 'failed' ? -1 : 0))
      : tasks.filter((t) => t.status === status)
    return { status, cfg: STATUS_CONFIG[status], rows }
  })
  const counts = Object.fromEntries(grouped.map((g) => [g.status, g.rows.length])) as Record<TaskStatus, number>
  // Failed shares the running column visually but is the one state that needs
  // action — count it separately so the header stat doesn't hide it.
  const failedCount = tasks.filter((t) => t.status === 'failed').length
  const runningCount = counts.running - failedCount

  const [colOverrides, setColOverrides] = useState<ColOverrides>(readColOverrides)

  // Always show all four columns so the kanban's workflow stays visible —
  // empty columns render a placeholder, they don't auto-collapse. Collapsing
  // is a manual, per-column choice the user makes via the header chevron.
  const isExpanded = (status: TaskStatus) => colOverrides[status] ?? true

  const toggleCol = (status: TaskStatus) => {
    setColOverrides((prev) => {
      const next = { ...prev, [status]: !isExpanded(status) }
      try { localStorage.setItem(COLS_KEY, JSON.stringify(next)) } catch { /* ignore */ }
      return next
    })
  }

  const switchView = (mode: ViewMode) => {
    setViewMode(mode)
    try { localStorage.setItem(VIEW_KEY, mode) } catch { /* ignore */ }
  }

  const handleDragStart = (event: DragStartEvent) => {
    const task = tasks.find((t) => t.id === event.active.id)
    setActiveTask(task ?? null)
  }

  const handleDragEnd = async (event: DragEndEvent) => {
    setActiveTask(null)
    const { active, over } = event
    if (!over) return
    const task = tasks.find((t) => t.id === active.id)
    if (!task) return
    const sourceStatus = task.status === 'failed' ? 'running' : task.status
    const targetStatus = over.id as string
    if (sourceStatus === targetStatus) return
    const key = `${sourceStatus}→${targetStatus}`
    const action = VALID_TRANSITIONS[key]
    if (!action) { toast.error(`Can't move from ${sourceStatus} to ${targetStatus}`); return }
    try {
      if (action === 'start') await api.startTask(task.id, task.assigned_agent_id || undefined)
      else if (action === 'complete') await api.completeTask(task.id)
      onChanged()
    } catch (err) { toast.error((err as Error)?.message || `${action} failed`) }
  }

  return (
    <div className="relative flex flex-col h-full overflow-hidden">
      <header className="flex flex-shrink-0 items-center justify-between px-6 py-4 border-b border-border">
        {/* Single row: tabs, then the stats inline — everything shares one
            centerline with the action buttons on the right. */}
        <div className="flex items-center gap-2.5">
          {chatEnabled && onOpenChat ? (
            <ModeTabs active="board" onChange={(v) => v === 'chat' && onOpenChat()} />
          ) : (
            <h1 className="text-lg font-bold text-foreground">Tasks</h1>
          )}
          <p className="text-xs text-muted-foreground">
            {tasks.length} total · {runningCount} running · {counts.review} review
            {failedCount > 0 && (
              <span className="font-bold text-destructive"> · {failedCount} failed</span>
            )}
          </p>
        </div>
        <div className="flex items-center gap-3">
          {/* Member filter — whose board you're looking at */}
          <DropdownMenu>
            <DropdownMenuTrigger
              className={cn(
                buttonVariants({ variant: memberFilter !== 'me' ? 'secondary' : 'outline', size: 'sm' }),
                'gap-1.5',
              )}
            >
              {memberFilter === 'me' ? (
                <User className="size-3.5" />
              ) : memberFilter === 'all' ? (
                <Users className="size-3.5" />
              ) : (
                <AgentAvatar
                  name={memberLabel(filterMember)}
                  seed={memberFilter}
                  size={16}
                />
              )}
              <span className="max-w-[9rem] truncate">
                {memberFilter === 'me'
                  ? 'My tasks'
                  : memberFilter === 'all'
                    ? 'All members'
                    : memberLabel(filterMember)}
              </span>
              <ChevronDown className="size-3.5 text-muted-foreground" />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="max-h-96 w-64 overflow-y-auto">
              <DropdownMenuItem onClick={() => onMemberFilter('me')} className="gap-2.5">
                <span className="flex size-6 shrink-0 items-center justify-center rounded-full bg-muted">
                  <User className="size-3.5 text-muted-foreground" />
                </span>
                <span className="flex-1 truncate">My tasks</span>
                {memberFilter === 'me' && <Check className="size-4 shrink-0" />}
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => onMemberFilter('all')} className="gap-2.5">
                <span className="flex size-6 shrink-0 items-center justify-center rounded-full bg-muted">
                  <Users className="size-3.5 text-muted-foreground" />
                </span>
                <span className="flex-1 truncate">All members</span>
                {memberFilter === 'all' && <Check className="size-4 shrink-0" />}
              </DropdownMenuItem>
              {members.some((m) => m.id !== me.id) && (
                <>
                  <DropdownMenuSeparator />
                  <p className="px-2 py-1 text-[10px] font-medium uppercase tracking-wider text-muted-foreground/70">
                    Members
                  </p>
                </>
              )}
              {members.filter((m) => m.id !== me.id).map((m) => (
                <DropdownMenuItem
                  key={m.id}
                  onClick={() => onMemberFilter(m.id)}
                  className="gap-2.5"
                >
                  <AgentAvatar name={memberLabel(m)} seed={m.id} size={24} />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-sm">{memberLabel(m)}</span>
                    {m.name && m.name !== m.email && (
                      <span className="block truncate text-xs text-muted-foreground">{m.email}</span>
                    )}
                  </span>
                  {memberFilter === m.id && <Check className="size-4 shrink-0" />}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>

          {/* Agent filter — global, composes with the member scope so you can
              e.g. see everyone's tasks assigned to PCT. Matches on
              assigned_agent_id; the list is your agents plus public ones. */}
          <DropdownMenu>
            <DropdownMenuTrigger
              className={cn(
                buttonVariants({ variant: agentFilter ? 'secondary' : 'outline', size: 'sm' }),
                'gap-1.5',
              )}
            >
              <ListFilter className="size-3.5" />
              <span className="max-w-[10rem] truncate">{filterAgent ? filterAgent.name : 'Filter'}</span>
              <ChevronDown className="size-3.5 text-muted-foreground" />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="max-h-80 w-56 overflow-y-auto">
              <DropdownMenuItem onClick={() => onAgentFilter(null)} className="justify-between">
                All agents
                {!agentFilter && <Check className="size-4" />}
              </DropdownMenuItem>
              {agents.length > 0 && <DropdownMenuSeparator />}
              {agents.map((a) => (
                <DropdownMenuItem
                  key={a.id}
                  onClick={() => onAgentFilter(a.id)}
                  className="justify-between gap-2"
                >
                  <span className="truncate">{a.name}</span>
                  {agentFilter === a.id && <Check className="size-4 shrink-0" />}
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>

          {/* Board / List toggle */}
          <div className="flex rounded-lg border border-border bg-muted p-0.5">
            <button
              type="button"
              onClick={() => switchView('board')}
              className={cn(
                'flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition-colors',
                viewMode === 'board' ? 'bg-card text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground',
              )}
            >
              <LayoutGrid className="size-3.5" />
              Board
            </button>
            <button
              type="button"
              onClick={() => switchView('list')}
              className={cn(
                'flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition-colors',
                viewMode === 'list' ? 'bg-card text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground',
              )}
            >
              <List className="size-3.5" />
              List
            </button>
          </div>
          <Button size="sm" className="border-2 border-foreground/30 shadow-[2px_2px_0_var(--border)]" onClick={onCreateTask}>
            <Plus className="size-4" />
            New Task
          </Button>
        </div>
      </header>

      {viewMode === 'list' ? (
        <TaskListView
          tasks={tasks}
          agents={agents}
          isEditable={canEdit}
          ownerOf={ownerOf}
          selectedID={selectedID}
          onSelect={onSelect}
          selectMode={selectMode}
          selectedIDs={selectedIDs}
          onToggleSelect={toggleSelect}
          onToggleMany={toggleMany}
          busy={busy}
          onComplete={doComplete}
          onArchive={requestArchive}
          onRequestDelete={requestDelete}
        />
      ) : (
        <div className="flex-1 overflow-hidden p-5">
          <DndContext sensors={sensors} onDragStart={handleDragStart} onDragEnd={handleDragEnd}>
            <div className="flex h-full gap-3">
              {grouped.map((col) => {
                // Only editable tasks are selectable — others' cards are
                // read-only (admin can act on anyone's, see canEdit).
                const colIDs = col.rows.filter(canEdit).map((r) => r.id)
                const colSelected = col.rows.filter((t) => selectedIDs.has(t.id))
                const selectState = colSelected.length === 0 ? 'none' : colSelected.length === colIDs.length ? 'all' : 'some'
                return (
                <DroppableColumn
                  key={col.status}
                  status={col.status}
                  cfg={col.cfg}
                  count={col.rows.length}
                  collapsed={!isExpanded(col.status)}
                  onToggle={() => toggleCol(col.status)}
                  selectState={selectState}
                  onToggleAll={() => toggleMany(colIDs, selectState !== 'all')}
                  actions={
                    <BatchActions
                      selected={colSelected}
                      busy={busy}
                      onComplete={doComplete}
                      onArchive={requestArchive}
                      onRequestDelete={requestDelete}
                    />
                  }
                >
                  {col.rows.length === 0 ? (
                    <div className="flex items-center justify-center py-6">
                      <p className="text-xs text-muted-foreground italic">{EMPTY_HINT[col.status]}</p>
                    </div>
                  ) : (
                    col.rows.map((t, i) => (
                      <DraggableCard
                        key={t.id}
                        task={t}
                        agent={t.assigned_agent_id ? agentsByID.get(t.assigned_agent_id) : undefined}
                        owner={ownerOf(t)}
                        selected={selectMode ? selectedIDs.has(t.id) : t.id === selectedID}
                        onClick={() => (selectMode && canEdit(t) ? toggleSelect(t.id) : onSelect(t.id))}
                        disabled={selectMode || !canDrag(t) || !canEdit(t)}
                        isDragging={activeTask?.id === t.id}
                        selectable={selectMode && canEdit(t)}
                        // Cap the entrance stagger so a long column doesn't
                        // make its tail wait out a full second on every filter.
                        style={{ animationDelay: `${Math.min(i, 8) * 40}ms` }}
                      />
                    ))
                  )}
                </DroppableColumn>
                )
              })}
            </div>

            <DragOverlay dropAnimation={null}>
              {activeTask && (
                <div className="rotate-2 scale-105">
                  <TaskCard
                    task={activeTask}
                    agent={activeTask.assigned_agent_id ? agentsByID.get(activeTask.assigned_agent_id) : undefined}
                    owner={ownerOf(activeTask)}
                    selected={false}
                    onClick={() => {}}
                    overlay
                  />
                </div>
              )}
            </DragOverlay>
          </DndContext>
        </div>
      )}

      <Dialog open={showArchive} onOpenChange={(o) => !o && !busy && setShowArchive(false)}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>Archive {archiveIDs.length} task{archiveIDs.length === 1 ? '' : 's'}?</DialogTitle>
          </DialogHeader>
          <div className="space-y-2 text-sm">
            <p>
              Each task is folded into a static report you can reopen from the Archived
              dialog. Your runtime must be online to capture the final transcripts.
            </p>
            <p className="text-xs font-medium text-destructive">
              This cannot be undone: live chat history is deleted, and each task's
              workspace directory — including any files the agents created there — is
              removed.
            </p>
          </div>
          <DialogFooter>
            <Button type="button" variant="secondary" onClick={() => setShowArchive(false)} disabled={busy}>Cancel</Button>
            <Button
              type="button"
              disabled={busy}
              onClick={async () => {
                await runBatch(archiveIDs, api.archiveTasks, 'Archived')
                setShowArchive(false)
              }}
            >
              {busy ? 'Archiving…' : 'Archive'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={showDelete} onOpenChange={(o) => !o && !busy && setShowDelete(false)}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>Delete {deleteIDs.length} task{deleteIDs.length === 1 ? '' : 's'}?</DialogTitle>
          </DialogHeader>
          <div className="space-y-2 text-sm">
            <p>This permanently removes the selected tasks and their reports. This cannot be undone.</p>
          </div>
          <DialogFooter>
            <Button type="button" variant="secondary" onClick={() => setShowDelete(false)} disabled={busy}>Cancel</Button>
            <Button
              type="button"
              variant="destructive"
              disabled={busy}
              onClick={async () => {
                await runBatch(deleteIDs, api.deleteTasks, 'Deleted')
                setShowDelete(false)
              }}
            >
              {busy ? 'Deleting…' : 'Delete'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
