import { useEffect, useMemo, useState } from 'react'
import { Archive, ExternalLink, Loader2, Search, Trash2 } from 'lucide-react'
import { toast } from 'sonner'
import { api, type Agent, type ArchivedTask } from '../api/client'
import { openReport } from '../lib/openReport'
import {
  Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { relative } from '../lib/time'

interface Props {
  isOpen: boolean
  onClose: () => void
  agents: Agent[]
}

// ArchivedDialog lists the current user's archived tasks with a title
// filter and per-row delete. The list is refetched every time the dialog
// opens — archive actions happen elsewhere (ChatPane / board batch) and
// the natural cadence of opening the dialog is low enough that a
// stale-while-revalidate strategy isn't worth the complexity.
//
// Clicking "View Report" calls `openReport` which fetches the cached
// JSONL, renders it client-side (tracecc for Claude transcripts, the
// messages renderer for normalized snapshots), and opens the HTML in a
// new tab.
export function ArchivedDialog({ isOpen, onClose, agents }: Props) {
  const [items, setItems] = useState<ArchivedTask[]>([])
  const [loading, setLoading] = useState(false)
  const [opening, setOpening] = useState<string | null>(null)
  const [query, setQuery] = useState('')
  // Delete flow: the row's trash button stages the task here; the confirm
  // dialog commits it. Deleting an archived task drops the DB row AND its
  // cached report JSONL — gone for good.
  const [deleting, setDeleting] = useState<ArchivedTask | null>(null)
  const [deleteBusy, setDeleteBusy] = useState(false)

  useEffect(() => {
    if (!isOpen) return
    let cancelled = false
    setLoading(true)
    setQuery('')
    api.listArchivedTasks()
      .then((rows) => { if (!cancelled) setItems(rows) })
      .catch((err) => {
        if (!cancelled) toast.error((err as Error)?.message || 'failed to load archived tasks')
      })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [isOpen])

  const agentsByID = new Map(agents.map((a) => [a.id, a]))

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return items
    return items.filter((t) => t.title.toLowerCase().includes(q))
  }, [items, query])

  const handleOpen = async (task: ArchivedTask) => {
    setOpening(task.id)
    try {
      await openReport(task.id, task.title)
    } catch (err) {
      toast.error((err as Error)?.message || 'failed to open report')
    } finally {
      setOpening(null)
    }
  }

  const confirmDelete = async () => {
    if (!deleting) return
    setDeleteBusy(true)
    try {
      await api.deleteTask(deleting.id)
      setItems((prev) => prev.filter((t) => t.id !== deleting.id))
      toast.success('Archived task deleted')
      setDeleting(null)
    } catch (err) {
      toast.error((err as Error)?.message || 'delete failed')
    } finally {
      setDeleteBusy(false)
    }
  }

  return (
    <Dialog open={isOpen} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Archive className="size-4" />
            Archived tasks
          </DialogTitle>
        </DialogHeader>

        {(items.length > 0 || query !== '') && (
          <div className="relative">
            <Search className="pointer-events-none absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Search by title…"
              className="pl-8"
            />
          </div>
        )}

        <div className="max-h-[60vh] overflow-y-auto">
          {loading ? (
            <div className="flex items-center justify-center py-12 text-sm text-muted-foreground">
              <Loader2 className="mr-2 size-4 animate-spin" /> loading…
            </div>
          ) : items.length === 0 ? (
            <p className="py-12 text-center text-base text-muted-foreground italic">
              Nothing archived yet~
            </p>
          ) : filtered.length === 0 ? (
            <p className="py-12 text-center text-sm text-muted-foreground italic">
              No archived task matches "{query.trim()}"
            </p>
          ) : (
            <ul className="divide-y divide-border">
              {filtered.map((t) => {
                const agent = t.assigned_agent_id ? agentsByID.get(t.assigned_agent_id) : undefined
                const disabled = !t.has_report
                return (
                  <li key={t.id} className="flex items-center gap-3 py-3">
                    <div className="min-w-0 flex-1">
                      <p className="truncate text-sm font-bold text-foreground">{t.title}</p>
                      <p className="mt-0.5 text-xs text-muted-foreground">
                        {agent ? <span>{agent.name}</span> : <span className="italic">unassigned</span>}
                        {' · archived '}
                        {relative(t.archived_at)}
                        {disabled && <span className="ml-2 rounded border border-border px-1 py-px text-[10px] uppercase">no report</span>}
                      </p>
                    </div>
                    <Button
                      size="sm"
                      variant="outline"
                      className="border-2 border-border"
                      disabled={disabled || opening === t.id}
                      title={disabled ? 'No report was cached for this task' : 'Open report in new tab'}
                      onClick={() => handleOpen(t)}
                    >
                      {opening === t.id ? <Loader2 className="size-3.5 animate-spin" /> : <ExternalLink className="size-3.5" />}
                      View Report
                    </Button>
                    <Button
                      size="sm"
                      variant="ghost"
                      className="text-muted-foreground hover:text-destructive"
                      title="Delete this archived task and its report"
                      onClick={() => setDeleting(t)}
                    >
                      <Trash2 className="size-3.5" />
                    </Button>
                  </li>
                )
              })}
            </ul>
          )}
        </div>
      </DialogContent>

      <Dialog open={!!deleting} onOpenChange={(o) => !o && !deleteBusy && setDeleting(null)}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>Delete archived task?</DialogTitle>
          </DialogHeader>
          <div className="space-y-2 text-sm">
            <p>
              Delete <span className="font-semibold">{deleting?.title}</span> and its
              cached report? This cannot be undone.
            </p>
          </div>
          <DialogFooter>
            <Button type="button" variant="secondary" onClick={() => setDeleting(null)} disabled={deleteBusy}>Cancel</Button>
            <Button type="button" variant="destructive" onClick={confirmDelete} disabled={deleteBusy}>
              {deleteBusy ? 'Deleting…' : 'Delete'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </Dialog>
  )
}
