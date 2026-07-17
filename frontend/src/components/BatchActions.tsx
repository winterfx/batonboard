import { Archive, CheckCircle2, Trash2 } from 'lucide-react'
import type { Task } from '../api/client'
import { Button } from '@/components/ui/button'

interface Props {
  /** The currently-selected tasks within this column / group. */
  selected: Task[]
  busy: boolean
  onComplete: (ids: string[]) => void
  onArchive: (ids: string[]) => void
  onRequestDelete: (ids: string[]) => void
}

const BTN = 'h-7 border-2 border-foreground/30 px-2 text-xs shadow-[2px_2px_0_var(--border)]'

/**
 * Contextual batch actions for one column/group. Each button targets the
 * subset of the selection its status allows: `review` → complete (→ done),
 * `done` → archive, and delete works on anything except `running` (which
 * must be cancelled first). Renders nothing when the column has no
 * selection.
 */
export function BatchActions({ selected, busy, onComplete, onArchive, onRequestDelete }: Props) {
  if (selected.length === 0) return null
  const completable = selected.filter((t) => t.status === 'review').map((t) => t.id)
  const archivable = selected.filter((t) => t.status === 'done').map((t) => t.id)
  const deletable = selected.filter((t) => t.status !== 'running').map((t) => t.id)

  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {completable.length > 0 && (
        <Button size="sm" disabled={busy} onClick={() => onComplete(completable)} className={BTN}>
          <CheckCircle2 className="size-3.5" />
          Done ({completable.length})
        </Button>
      )}
      {archivable.length > 0 && (
        <Button size="sm" disabled={busy} onClick={() => onArchive(archivable)} className={BTN}>
          <Archive className="size-3.5" />
          Archive ({archivable.length})
        </Button>
      )}
      {deletable.length > 0 && (
        <Button size="sm" variant="destructive" disabled={busy} onClick={() => onRequestDelete(deletable)} className={BTN}>
          <Trash2 className="size-3.5" />
          Delete ({deletable.length})
        </Button>
      )}
    </div>
  )
}
