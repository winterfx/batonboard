import { useState } from 'react'
import type { Agent, Task } from '../api/client'
import { AgentAvatar } from './AgentAvatar'
import { BatchActions } from './BatchActions'
import { CheckBox } from './CheckBox'
import { STATUS_CONFIG, STATUS_ORDER, PRIORITY_CONFIG, LOUD_PRIORITIES, QUIET_PRIORITIES } from '../lib/status'
import { formatTitle } from '../lib/tasks'
import { relative } from '../lib/time'
import { cn } from '../lib/utils'

interface Props {
  tasks: Task[]
  agents: Agent[]
  /** Whether a row may be selected/acted on. Defaults to all-editable. */
  isEditable?: (t: Task) => boolean
  /** Owner chip for cross-member views; undefined hides the column. */
  ownerOf?: (t: Task) => { id: string; name: string } | undefined
  selectedID: string | null
  onSelect: (id: string) => void
  selectMode?: boolean
  selectedIDs?: Set<string>
  onToggleSelect?: (id: string) => void
  onToggleMany?: (ids: string[], select: boolean) => void
  busy?: boolean
  onComplete?: (ids: string[]) => void
  onArchive?: (ids: string[]) => void
  onRequestDelete?: (ids: string[]) => void
}

const INITIAL_SHOW = 8

export function TaskListView({
  tasks,
  agents,
  isEditable = () => true,
  ownerOf = () => undefined,
  selectedID,
  onSelect,
  selectMode = false,
  selectedIDs,
  onToggleSelect,
  onToggleMany,
  busy = false,
  onComplete,
  onArchive,
  onRequestDelete,
}: Props) {
  const agentsByID = new Map(agents.map((a) => [a.id, a]))
  const selected = selectedIDs ?? new Set<string>()

  const grouped = STATUS_ORDER.map((status) => {
    const rows = status === 'running'
      ? tasks.filter((t) => t.status === 'running' || t.status === 'failed')
      : tasks.filter((t) => t.status === status)
    return { status, cfg: STATUS_CONFIG[status], rows }
  })

  return (
    <div className="flex-1 overflow-y-auto">
      <div className="mx-auto max-w-[1100px] px-5 py-4">
        {/* Column header */}
        <div className="mb-2 flex items-center gap-3 border-b border-border px-3 pb-2 text-[11px] font-medium text-muted-foreground/70">
          {selectMode && <span className="w-4" />} {/* checkbox space */}
          <span className="w-5" /> {/* priority dot space */}
          <span className="flex-1">Task</span>
          <span className="w-32 text-right">Assignee</span>
          <span className="w-14 text-right">Updated</span>
        </div>

        {grouped.map((group) => {
          if (group.rows.length === 0) return null
          return (
            <GroupSection
              key={group.status}
              cfg={group.cfg}
              rows={group.rows}
              isEditable={isEditable}
              ownerOf={ownerOf}
              agentsByID={agentsByID}
              selectedID={selectedID}
              onSelect={onSelect}
              selectMode={selectMode}
              selected={selected}
              onToggleSelect={onToggleSelect}
              onToggleMany={onToggleMany}
              busy={busy}
              onComplete={onComplete}
              onArchive={onArchive}
              onRequestDelete={onRequestDelete}
            />
          )
        })}
      </div>
    </div>
  )
}

function GroupSection({ cfg, rows, isEditable, ownerOf, agentsByID, selectedID, onSelect, selectMode, selected, onToggleSelect, onToggleMany, busy, onComplete, onArchive, onRequestDelete }: {
  cfg: { label: string; dotColor: string }
  rows: Task[]
  isEditable: (t: Task) => boolean
  ownerOf: (t: Task) => { id: string; name: string } | undefined
  agentsByID: Map<string, Agent>
  selectedID: string | null
  onSelect: (id: string) => void
  selectMode: boolean
  selected: Set<string>
  onToggleSelect?: (id: string) => void
  onToggleMany?: (ids: string[], select: boolean) => void
  busy: boolean
  onComplete?: (ids: string[]) => void
  onArchive?: (ids: string[]) => void
  onRequestDelete?: (ids: string[]) => void
}) {
  const [expanded, setExpanded] = useState(false)
  const visible = expanded ? rows : rows.slice(0, INITIAL_SHOW)
  const remaining = rows.length - INITIAL_SHOW

  // Select-all only targets editable (own) rows — others are read-only.
  const editableRows = rows.filter(isEditable)
  const groupIDs = editableRows.map((r) => r.id)
  const selectedRows = rows.filter((r) => selected.has(r.id))
  const selectedInGroup = selectedRows.length
  const allSelected = selectedInGroup === editableRows.length && editableRows.length > 0

  return (
    <section className="mb-4">
      <div className="mb-1 flex items-center gap-2 px-3 py-1.5">
        <button
          type="button"
          onClick={() => onToggleMany?.(groupIDs, !allSelected)}
          aria-label={allSelected ? `Deselect all ${cfg.label}` : `Select all ${cfg.label}`}
          title={allSelected ? 'Deselect all' : 'Select all'}
        >
          <CheckBox checked={allSelected} partial={selectedInGroup > 0 && !allSelected} />
        </button>
        <span className={cn('h-2.5 w-2.5 rounded-full', cfg.dotColor)} />
        <span className="text-sm font-semibold text-foreground">
          {cfg.label}
        </span>
        <span className="text-xs text-muted-foreground">
          {selectedInGroup > 0 ? `${selectedInGroup}/${rows.length}` : rows.length}
        </span>
        {selectedInGroup > 0 && (
          <div className="ml-auto">
            <BatchActions
              selected={selectedRows}
              busy={busy}
              onComplete={(ids) => onComplete?.(ids)}
              onArchive={(ids) => onArchive?.(ids)}
              onRequestDelete={(ids) => onRequestDelete?.(ids)}
            />
          </div>
        )}
      </div>
      <div className="flex flex-col">
        {visible.map((task) => (
          <ListRow
            key={task.id}
            task={task}
            agent={task.assigned_agent_id ? agentsByID.get(task.assigned_agent_id) : undefined}
            owner={ownerOf(task)}
            selected={selectMode ? selected.has(task.id) : task.id === selectedID}
            onClick={() => (selectMode && isEditable(task) ? onToggleSelect?.(task.id) : onSelect(task.id))}
            selectMode={selectMode && isEditable(task)}
          />
        ))}
        {!expanded && remaining > 0 && (
          <button
            type="button"
            onClick={() => setExpanded(true)}
            className="px-3 py-2 text-center text-xs font-medium text-muted-foreground hover:text-foreground"
          >
            + {remaining} more
          </button>
        )}
      </div>
    </section>
  )
}

function ListRow({ task, agent, owner, selected, onClick, selectMode }: {
  task: Task
  agent: Agent | undefined
  owner?: { id: string; name: string }
  selected: boolean
  onClick: () => void
  selectMode: boolean
}) {
  // Same tiers as the board card: high/medium get a colored dot, low renders
  // an invisible placeholder (keeps column alignment without false signal).
  const priorityCfg = task.priority ? PRIORITY_CONFIG[task.priority] : null
  const loud = !!task.priority && (LOUD_PRIORITIES.has(task.priority) || QUIET_PRIORITIES.has(task.priority))
  const dotColor = priorityCfg && loud
    ? priorityCfg.color.replace('text-', 'bg-')
    : 'bg-transparent'

  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        'group flex items-center gap-3 rounded px-3 py-2 text-left transition-colors',
        'border-b border-border/40',
        'hover:bg-accent',
        selected && 'bg-accent border-l-[3px] border-l-brand',
      )}
    >
      {selectMode && <CheckBox checked={selected} />}

      {/* Priority dot */}
      <span
        className={cn('h-2 w-2 shrink-0 rounded-full', dotColor)}
        title={priorityCfg?.label}
      />

      {/* Title */}
      <p
        className={cn(
          'min-w-0 flex-1 truncate text-sm text-foreground group-hover:underline',
          task.status === 'done' && 'text-muted-foreground line-through decoration-muted-foreground/50',
        )}
      >
        {formatTitle(task)}
      </p>

      {/* Owner (cross-member views only) */}
      {owner && (
        <span className="flex w-28 shrink-0 items-center justify-end gap-1.5" title={`Owner: ${owner.name}`}>
          <AgentAvatar name={owner.name} seed={owner.id} size={18} />
          <span className="truncate text-xs text-muted-foreground">{owner.name}</span>
        </span>
      )}

      {/* Assignee column */}
      <div className="flex w-32 shrink-0 items-center justify-end gap-1.5">
        {agent && (
          <>
            <AgentAvatar name={agent.name} seed={agent.id} size={18} />
            <span className="truncate text-xs text-muted-foreground">{agent.name}</span>
          </>
        )}
      </div>

      {/* Updated time */}
      <span className="w-14 shrink-0 text-right text-xs text-muted-foreground">
        {relative(task.updated_at)}
      </span>
    </button>
  )
}
