import { useState } from 'react'
import { Activity } from 'lucide-react'
import { api } from '../api/client'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { TaskTrail, type TrailSource } from './TaskTrail'

// A small per-card affordance: peek at a task's progress trail without
// navigating into it. The data (tool calls) isn't carried in the task list,
// so we lazy-fetch this one task's messages on open — same single request the
// ChatPane makes, but no board-wide fan-out.
export function TaskTrailPopover({ taskId }: { taskId: string }) {
  const [open, setOpen] = useState(false)
  const [items, setItems] = useState<TrailSource[] | null>(null)
  const [loading, setLoading] = useState(false)

  const load = async () => {
    setLoading(true)
    try {
      const msgs = await api.taskMessages(taskId)
      setItems(msgs.map((m) => ({ key: m.id, kind: m.kind, name: m.name, meta: m.meta, content: m.content })))
    } catch {
      setItems([])
    } finally {
      setLoading(false)
    }
  }

  return (
    <Popover
      open={open}
      onOpenChange={(o) => {
        setOpen(o)
        if (o) void load() // refetch each open so a running task stays fresh
      }}
    >
      <PopoverTrigger
        nativeButton={false}
        render={<span />}
        onClick={(e) => e.stopPropagation()}
        aria-label="Progress trail"
        title="Progress trail"
        className="inline-flex size-5 shrink-0 items-center justify-center rounded text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
      >
        <Activity className="size-3.5" />
      </PopoverTrigger>
      <PopoverContent
        align="end"
        className="max-h-[26rem] w-96 overflow-y-auto p-2"
        onClick={(e) => e.stopPropagation()}
      >
        {loading && !items ? (
          <p className="px-1 py-2 text-xs text-muted-foreground">Loading…</p>
        ) : items && items.length > 0 ? (
          <TaskTrail items={items} className="border-0 bg-transparent p-0" />
        ) : (
          <p className="px-1 py-2 text-xs text-muted-foreground">No activity yet.</p>
        )}
      </PopoverContent>
    </Popover>
  )
}
