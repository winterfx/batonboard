import { useDroppable } from '@dnd-kit/core'
import { ChevronRight } from 'lucide-react'
import { CheckBox } from './CheckBox'
import { cn } from '../lib/utils'
import type { TaskStatus } from '../lib/status'

type SelectState = 'none' | 'some' | 'all'

interface Props {
  status: TaskStatus
  cfg: { label: string; dotColor: string }
  count: number
  collapsed: boolean
  onToggle: () => void
  /** Aggregate selection state of this column's tasks. */
  selectState?: SelectState
  /** Toggle select-all for this column. */
  onToggleAll?: () => void
  /** Contextual batch-action buttons, shown when this column has a selection. */
  actions?: React.ReactNode
  children: React.ReactNode
}

export function DroppableColumn({ status, cfg, count, collapsed, onToggle, selectState = 'none', onToggleAll, actions, children }: Props) {
  const { setNodeRef, isOver } = useDroppable({ id: status, disabled: collapsed })

  if (collapsed) {
    return (
      <div
        className="flex w-10 shrink-0 flex-col items-center rounded border border-border bg-card/50 py-3"
      >
        <button
          type="button"
          onClick={onToggle}
          className="flex flex-col items-center gap-2 hover:opacity-70"
          aria-label={`Expand ${cfg.label}`}
          title={`${cfg.label} (${count})`}
        >
          <ChevronRight className="size-3.5 text-muted-foreground" />
          <span className={cn('h-2.5 w-2.5 rounded-full', cfg.dotColor)} />
          {count > 0 && (
            <span className="text-xs font-bold text-foreground">{count}</span>
          )}
          <span className="text-[11px] font-medium text-muted-foreground [writing-mode:vertical-lr]">
            {cfg.label}
          </span>
        </button>
      </div>
    )
  }

  return (
    <div
      ref={setNodeRef}
      className={cn(
        'flex flex-1 min-w-[200px] flex-col rounded border bg-card/50 p-3 transition-colors duration-150',
        isOver ? 'border-success/60 bg-success/5' : 'border-border',
      )}
    >
      <div className="mb-3 border-b border-dashed border-border pb-2">
        <div className="flex items-center gap-2 px-1">
          {count > 0 && onToggleAll && (
            <button
              type="button"
              onClick={onToggleAll}
              aria-label={selectState === 'all' ? `Deselect all ${cfg.label}` : `Select all ${cfg.label}`}
              title={selectState === 'all' ? 'Deselect all' : 'Select all'}
            >
              <CheckBox checked={selectState === 'all'} partial={selectState === 'some'} />
            </button>
          )}
          <button
            type="button"
            onClick={onToggle}
            className="flex items-center gap-1.5 hover:opacity-70"
            aria-label={`Collapse ${cfg.label}`}
          >
            <ChevronRight className="size-3.5 rotate-90 text-muted-foreground transition-transform" />
            <span className={cn('h-2.5 w-2.5 rounded-full', cfg.dotColor)} />
          </button>
          <span className="text-sm font-bold text-foreground">
            {cfg.label}
          </span>
          <span className="ml-auto text-xs font-bold text-muted-foreground">
            {count}
          </span>
        </div>
        {actions && selectState !== 'none' && (
          <div className="mt-2 px-1">{actions}</div>
        )}
      </div>
      <div className="flex-1 space-y-3 overflow-y-auto">
        {children}
      </div>
    </div>
  )
}
