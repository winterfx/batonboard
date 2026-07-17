import { memo, useEffect, useState } from 'react'
import { Check, ExternalLink, Link2 } from 'lucide-react'
import type { Agent, Task } from '../api/client'
import { AgentAvatar } from './AgentAvatar'
import { CheckBox } from './CheckBox'
import { TaskTrailPopover } from './TaskTrailPopover'
import { PriorityIcon } from './PriorityIcon'
import { PRIORITY_CONFIG, LOUD_PRIORITIES, QUIET_PRIORITIES } from '../lib/status'
import { formatTitle } from '../lib/tasks'
import { relative } from '../lib/time'
import { colorsForKey } from '../lib/avatar'
import { classifyTool } from '../lib/toolTrail'
import { useTaskEvents } from '../lib/taskEventsContext'
import { cn } from '../lib/utils'

interface Props {
  task: Task
  agent: Agent | undefined
  /** Task owner — shown when the board is in a cross-member view. */
  owner?: { id: string; name: string }
  selected: boolean
  onClick: () => void
  style?: React.CSSProperties
  overlay?: boolean
  /** When true, render a multi-select checkbox; `selected` reflects checked. */
  selectable?: boolean
  /** Card is a live drag source — show a grab cursor. */
  grabbable?: boolean
}

/** Strip unhelpful boilerplate from description */
function cleanDescription(desc: string | undefined): string | null {
  if (!desc) return null
  let cleaned = desc
  // "You were mentioned in PCT-12345: ..." → just the part after ":"
  if (cleaned.startsWith('You were mentioned in')) {
    const colonIdx = cleaned.indexOf(':')
    cleaned = colonIdx >= 0 ? cleaned.slice(colonIdx + 1).trim() : ''
  }
  return cleaned.length > 10 ? cleaned : null
}

// LiveActivity renders the running card's one-line "what is the agent doing
// right now" — the latest classified tool call from the live WS stream. This
// is what turns the board from a static list into a dashboard; the full trail
// stays one click away in the popover.
function LiveActivity({ taskID }: { taskID: string }) {
  const subscribe = useTaskEvents()
  const [line, setLine] = useState<string | null>(null)
  useEffect(() => {
    setLine(null)
    if (!subscribe) return
    return subscribe(taskID, (ev) => {
      if (ev.kind === 'tool_use') {
        const cls = classifyTool(ev.name, ev.meta)
        setLine(cls.detail ? `${cls.label} · ${cls.detail}` : cls.label)
      } else if (ev.kind === 'text') {
        setLine('writing response…')
      } else if (ev.kind === 'thinking') {
        setLine('thinking…')
      }
    })
  }, [taskID, subscribe])
  return (
    <p className="mt-1.5 flex items-center gap-1.5 text-xs text-muted-foreground">
      <span className="size-2.5 shrink-0 animate-spin rounded-full border border-muted-foreground/40 border-t-foreground" />
      <span className="truncate font-mono">{line ?? 'working…'}</span>
    </p>
  )
}

export const TaskCard = memo(function TaskCard({ task, agent, owner, selected, onClick, style, overlay, selectable, grabbable }: Props) {
  const priorityCfg = task.priority ? PRIORITY_CONFIG[task.priority] : null
  const running = task.status === 'running'
  const done = task.status === 'done'
  const description = cleanDescription(task.description)
  // Tint the left edge with the assignee's avatar color (same seed as
  // AgentAvatar) so the board reads at a glance who owns each card.
  const accent = agent ? colorsForKey(agent.id).fg : null

  // Share: copy a deep-link to this task (?task=<id> on the current board URL).
  // Reviewers and teammates alike can open it — the deep-link fetches the task
  // org-wide when it's outside the opener's review queue.
  const [copied, setCopied] = useState(false)
  const copyShareLink = (e: React.MouseEvent) => {
    e.stopPropagation()
    const url = `${window.location.origin}${window.location.pathname}?task=${task.id}`
    void navigator.clipboard
      ?.writeText(url)
      .then(() => {
        setCopied(true)
        window.setTimeout(() => setCopied(false), 1500)
      })
      .catch(() => {})
  }

  return (
    <button
      onClick={onClick}
      style={accent ? { ...style, borderLeftColor: accent, borderLeftWidth: 3 } : style}
      className={cn(
        'group/card relative block w-full text-left rounded border border-border bg-card p-3',
        'transition-[transform,box-shadow] duration-100',
        grabbable ? 'cursor-grab active:cursor-grabbing' : 'cursor-pointer',
        !overlay && 'animate-onboarding-enter',
        !overlay && !selected && 'hover:-translate-y-0.5 hover:shadow-[2px_2px_0_var(--border)]',
        overlay && 'shadow-[4px_4px_0_var(--border)] cursor-grabbing',
        selectable && 'pl-8',
        selected && 'border-foreground shadow-[2px_2px_0_var(--border)] -translate-y-0.5',
        running && !selected && 'border-beam',
      )}
    >
      {selectable && <CheckBox checked={selected} className="absolute left-2.5 top-3" />}
      <div className="flex items-start justify-between gap-2">
        <p
          className={cn(
            'text-sm font-bold leading-snug line-clamp-3 text-foreground',
            done && 'font-medium text-muted-foreground line-through decoration-muted-foreground/50',
          )}
        >
          {formatTitle(task)}
        </p>
        <div className="flex shrink-0 items-center gap-1">
          {task.status === 'failed' && (
            <span className="inline-flex items-center rounded border border-destructive/40 bg-destructive/10 px-1.5 py-0.5 text-xs font-bold text-destructive">
              Failed
            </span>
          )}
          {/* High urgency: full badge */}
          {priorityCfg && task.priority && LOUD_PRIORITIES.has(task.priority) && (
            <span
              className={cn(
                'inline-flex shrink-0 items-center gap-1 rounded border border-border px-1.5 py-0.5 text-xs font-bold',
                priorityCfg.badgeText,
              )}
            >
              <PriorityIcon priority={task.priority} className="h-3 w-3" inheritColor />
              {priorityCfg.label}
            </span>
          )}
          {/* Medium: just a dot */}
          {priorityCfg && task.priority && QUIET_PRIORITIES.has(task.priority) && (
            <span
              className={cn('h-2 w-2 shrink-0 rounded-full', priorityCfg.color.replace('text-', 'bg-'))}
              title={priorityCfg.label}
            />
          )}
        </div>
      </div>

      {description && (
        <p className="mt-1 text-xs text-muted-foreground line-clamp-1">{description}</p>
      )}

      {running && !overlay && <LiveActivity taskID={task.id} />}

      <div className="mt-2 flex items-center gap-1.5 overflow-hidden">
        {owner && (
          <span className="inline-flex min-w-0 items-center gap-1" title={`Owner: ${owner.name}`}>
            <AgentAvatar name={owner.name} seed={owner.id} size={18} />
            <span className="max-w-24 truncate text-xs text-muted-foreground">{owner.name}</span>
          </span>
        )}
        {owner && agent && <span className="h-3.5 w-px shrink-0 bg-border" aria-hidden />}
        {agent && (
          <span title={`Agent: ${agent.name}`}>
            <AgentAvatar name={agent.name} seed={agent.id} size={18} />
          </span>
        )}
        {task.external_url && task.external_key && (
          <a
            href={task.external_url}
            target="_blank"
            rel="noopener noreferrer"
            onClick={(e) => e.stopPropagation()}
            className="inline-flex shrink-0 items-center gap-0.5 text-xs text-muted-foreground hover:text-foreground"
            title={`Open ${task.external_key} in Jira`}
          >
            {task.external_key}
            <ExternalLink className="size-2.5" />
          </a>
        )}
        <span className="ml-auto shrink-0 text-xs text-muted-foreground">{relative(task.updated_at)}</span>
        {!overlay && (
          <span
            role="button"
            onClick={copyShareLink}
            aria-label="Copy share link"
            title={copied ? 'Link copied!' : 'Copy share link'}
            className={cn(
              'inline-flex size-5 shrink-0 items-center justify-center rounded text-muted-foreground transition-colors hover:bg-muted hover:text-foreground',
              !copied && 'opacity-0 group-hover/card:opacity-100',
            )}
          >
            {copied ? <Check className="size-3.5 text-brand" /> : <Link2 className="size-3.5" />}
          </span>
        )}
        {!overlay && task.status !== 'todo' && <TaskTrailPopover taskId={task.id} />}
      </div>
    </button>
  )
})
