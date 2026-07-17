import { ArrowLeft, Plus } from 'lucide-react'
import type { Agent, Task } from '../api/client'
import { AgentAvatar } from './AgentAvatar'
import { Button } from '@/components/ui/button'
import { STATUS_CONFIG, STATUS_ORDER, PRIORITY_CONFIG, LOUD_PRIORITIES, QUIET_PRIORITIES } from '../lib/status'
import { formatTitle } from '../lib/tasks'
import { cn } from '../lib/utils'

interface Props {
  tasks: Task[]
  agents: Agent[]
  selectedID: string | null
  onSelect: (id: string) => void
  /** Back to the full-width board (closes the chat). */
  onCloseChat: () => void
  onCreateTask: () => void
}

/**
 * Compact task list shown beside the ChatPane while a task's chat is open.
 * The full kanban is screen-level information density; squeezed into a split
 * it turns into visual noise. While chatting, the board demotes to this rail —
 * enough to see what else is in flight and switch tasks in one click — and the
 * kanban comes back full-width when the chat closes.
 */
export function TaskRail({ tasks, agents, selectedID, onSelect, onCloseChat, onCreateTask }: Props) {
  const agentsByID = new Map(agents.map((a) => [a.id, a]))

  const grouped = STATUS_ORDER.map((status) => {
    const rows = status === 'running'
      ? tasks.filter((t) => t.status === 'running' || t.status === 'failed')
      : tasks.filter((t) => t.status === status)
    return { status, cfg: STATUS_CONFIG[status], rows }
  })

  return (
    <div className="flex h-full w-72 shrink-0 flex-col border-r border-border">
      <header className="flex shrink-0 items-center gap-1.5 border-b border-border px-3 py-3">
        <Button
          variant="ghost"
          size="icon-sm"
          onClick={onCloseChat}
          title="Back to board"
          aria-label="Back to board"
        >
          <ArrowLeft className="size-4" />
        </Button>
        <h2 className="flex-1 text-sm font-bold text-foreground">Tasks</h2>
        <span className="text-xs text-muted-foreground">{tasks.length}</span>
        <Button
          variant="ghost"
          size="icon-sm"
          onClick={onCreateTask}
          title="New task"
          aria-label="New task"
        >
          <Plus className="size-4" />
        </Button>
      </header>

      <div className="flex-1 overflow-y-auto px-2 py-2">
        {grouped.map((group) => {
          if (group.rows.length === 0) return null
          return (
            <section key={group.status} className="mb-3">
              <div className="flex items-center gap-2 px-2 py-1.5">
                <span className={cn('h-2 w-2 rounded-full', group.cfg.dotColor)} />
                <span className="text-xs font-semibold text-foreground">{group.cfg.label}</span>
                <span className="text-xs text-muted-foreground">{group.rows.length}</span>
              </div>
              <div className="flex flex-col gap-px">
                {group.rows.map((task) => (
                  <RailRow
                    key={task.id}
                    task={task}
                    agent={task.assigned_agent_id ? agentsByID.get(task.assigned_agent_id) : undefined}
                    selected={task.id === selectedID}
                    onClick={() => onSelect(task.id)}
                  />
                ))}
              </div>
            </section>
          )
        })}
      </div>
    </div>
  )
}

function RailRow({ task, agent, selected, onClick }: {
  task: Task
  agent: Agent | undefined
  selected: boolean
  onClick: () => void
}) {
  // Same priority tiers as the board card / list row: high/medium get a
  // colored dot, low renders an invisible placeholder to keep alignment.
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
        'flex items-center gap-2 rounded px-2 py-1.5 text-left transition-colors',
        'hover:bg-accent',
        selected && 'bg-accent border-l-[3px] border-l-brand pl-[5px]',
      )}
    >
      <span className={cn('h-1.5 w-1.5 shrink-0 rounded-full', dotColor)} title={priorityCfg?.label} />
      <p
        className={cn(
          'min-w-0 flex-1 truncate text-[13px] text-foreground',
          task.status === 'done' && 'text-muted-foreground line-through decoration-muted-foreground/50',
        )}
      >
        {formatTitle(task)}
      </p>
      {agent && (
        <span title={agent.name} className="shrink-0">
          <AgentAvatar name={agent.name} seed={agent.id} size={16} />
        </span>
      )}
    </button>
  )
}
