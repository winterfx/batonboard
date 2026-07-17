import { useEffect, useMemo, useState } from 'react'
import { toast } from 'sonner'
import {
  Trash2, Play, AlertCircle, CheckCircle2, RefreshCw,
} from 'lucide-react'
import { api, type Agent, type Watcher } from '../api/client'
import { relative } from '../lib/time'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { WatcherForm } from './WatcherForm'
import { cn } from '../lib/utils'

interface Props {
  agents: Agent[]
  isOpen: boolean
  onClose: () => void
  // Auto-import is a shared, admin-managed pipeline. Non-admins may view it but
  // not change it, so the dialog renders read-only (no toggle/run/edit/delete).
  isAdmin: boolean
}

type View =
  | { mode: 'list' }
  | { mode: 'edit'; watcher: Watcher }
  | { mode: 'view'; watcher: Watcher }

// WatchersDialog is the management surface — list, toggle, run-now,
// edit, delete. Creation lives in CreateTaskDialog's Auto-import tab
// instead, so this dialog never has a blank-form mode.
export function WatchersDialog({ agents, isOpen, onClose, isAdmin }: Props) {
  const [view, setView] = useState<View>({ mode: 'list' })
  const [watchers, setWatchers] = useState<Watcher[]>([])
  const [sources, setSources] = useState<string[]>([])
  const [loading, setLoading] = useState(false)

  const refresh = async () => {
    setLoading(true)
    try {
      const [ws, ss] = await Promise.all([api.listWatchers(), api.listWatcherSources()])
      setWatchers(ws)
      setSources(ss)
    } catch (err) {
      toast.error((err as Error)?.message || 'load failed')
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    if (!isOpen) return
    setView({ mode: 'list' })
    void refresh()
  }, [isOpen])

  return (
    <Dialog open={isOpen} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>
            {view.mode === 'list'
              ? 'Auto-imports'
              : view.mode === 'view'
                ? 'Auto-import details'
                : 'Edit auto-import'}
          </DialogTitle>
        </DialogHeader>

        {view.mode === 'list' ? (
          <ListView
            watchers={watchers}
            agents={agents}
            loading={loading}
            readOnly={!isAdmin}
            onRefresh={refresh}
            // Admins edit; everyone else opens a read-only detail view.
            onOpen={(w) => setView({ mode: isAdmin ? 'edit' : 'view', watcher: w })}
          />
        ) : view.mode === 'view' ? (
          <WatcherDetail
            w={view.watcher}
            agent={view.watcher.agent_id ? agents.find((a) => a.id === view.watcher.agent_id) : undefined}
            onBack={() => setView({ mode: 'list' })}
          />
        ) : (
          <WatcherForm
            sources={sources}
            agents={agents}
            editing={view.watcher}
            showBack
            onCancel={() => setView({ mode: 'list' })}
            onSaved={async () => {
              setView({ mode: 'list' })
              await refresh()
            }}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

function ListView({
  watchers, agents, loading, readOnly, onRefresh, onOpen,
}: {
  watchers: Watcher[]
  agents: Agent[]
  loading: boolean
  readOnly: boolean
  onRefresh: () => void
  onOpen: (w: Watcher) => void
}) {
  const agentByID = useMemo(() => {
    const m = new Map<string, Agent>()
    for (const a of agents) m.set(a.id, a)
    return m
  }, [agents])

  return (
    <>
      <div className="-mt-1 flex items-center justify-between">
        <p className="text-xs text-muted-foreground">
          Auto-imports poll a source on a schedule and create tasks from new hits.
        </p>
        <Button variant="ghost" size="icon-sm" onClick={onRefresh} aria-label="Refresh" disabled={loading}>
          <RefreshCw className={cn('size-3.5', loading && 'animate-spin')} />
        </Button>
      </div>

      <div className="max-h-[55vh] overflow-y-auto -mx-1 px-1">
        {watchers.length === 0 ? (
          <p className="py-10 text-center text-sm text-muted-foreground italic">
            {readOnly ? 'no auto-imports configured ~' : 'no auto-imports yet — create one from the + Task button ~'}
          </p>
        ) : (
          <ul className="flex flex-col gap-2">
            {watchers.map((w) => (
              <WatcherRow key={w.id} w={w}
                agent={w.agent_id ? agentByID.get(w.agent_id) : undefined}
                readOnly={readOnly}
                onOpen={() => onOpen(w)} onChanged={onRefresh} />
            ))}
          </ul>
        )}
      </div>
    </>
  )
}

function WatcherRow({
  w, agent, readOnly, onOpen, onChanged,
}: {
  w: Watcher
  agent?: Agent
  readOnly: boolean
  onOpen: () => void
  onChanged: () => void
}) {
  const [busy, setBusy] = useState<'toggle' | 'run' | 'delete' | null>(null)

  const toggle = async (next: boolean) => {
    setBusy('toggle')
    try {
      await api.updateWatcher(w.id, { enabled: next })
      onChanged()
    } catch (err) {
      toast.error((err as Error)?.message || 'toggle failed')
    } finally { setBusy(null) }
  }
  const runNow = async () => {
    setBusy('run')
    try {
      await api.runWatcherNow(w.id)
      toast.success('queued — runner will pick it up within 15s')
      onChanged()
    } catch (err) {
      toast.error((err as Error)?.message || 'run failed')
    } finally { setBusy(null) }
  }
  const remove = async () => {
    if (!confirm(`Delete "${w.name}"? Tasks it already created stay.`)) return
    setBusy('delete')
    try {
      await api.deleteWatcher(w.id)
      onChanged()
    } catch (err) {
      toast.error((err as Error)?.message || 'delete failed')
    } finally { setBusy(null) }
  }

  return (
    <li className="rounded border-2 border-border bg-card px-3 py-2.5">
      <div className="flex items-start gap-2">
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-2">
            {/* Clickable for everyone: admins edit, others open a read-only view. */}
            <button
              type="button"
              onClick={onOpen}
              className="truncate text-left text-sm font-bold hover:underline"
            >
              {w.name}
            </button>
            <span className="rounded border border-border px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wider text-muted-foreground">
              {w.source}
            </span>
            {w.auto_start && (
              <span className="rounded bg-brand/20 px-1.5 py-0.5 text-[10px] font-bold text-brand">
                auto-start
              </span>
            )}
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
            <span>every {formatInterval(w.interval_sec)}</span>
            {agent && <span>→ {agent.name}</span>}
            {w.last_run_at ? (
              <span className="inline-flex items-center gap-1">
                <CheckCircle2 className="size-3 text-success" />
                ran {relative(w.last_run_at)}
              </span>
            ) : (
              <span className="italic">never run</span>
            )}
          </div>
          {w.last_error && (
            <div className="mt-1.5 inline-flex items-start gap-1.5 rounded bg-destructive/10 px-2 py-1 text-[11px] text-destructive">
              <AlertCircle className="size-3 shrink-0 mt-0.5" />
              <span className="break-all">{w.last_error}</span>
            </div>
          )}
        </div>

        {readOnly ? (
          <span className={cn(
            'shrink-0 rounded px-1.5 py-0.5 text-[10px] font-bold uppercase tracking-wider',
            w.enabled ? 'bg-success/20 text-success' : 'bg-muted text-muted-foreground',
          )}>
            {w.enabled ? 'on' : 'off'}
          </span>
        ) : (
          <div className="flex shrink-0 items-center gap-1">
            <Switch
              checked={w.enabled}
              disabled={busy === 'toggle'}
              onCheckedChange={(v) => toggle(v)}
              aria-label="Enabled"
            />
            <Button variant="ghost" size="icon-sm" onClick={runNow} disabled={busy === 'run' || !w.enabled}
              aria-label="Run now" title={w.enabled ? 'Run now' : 'Enable to run'}>
              <Play className="size-3.5" />
            </Button>
            <Button variant="ghost" size="icon-sm" onClick={remove} disabled={busy === 'delete'}
              aria-label="Delete" className="text-muted-foreground hover:text-destructive">
              <Trash2 className="size-3.5" />
            </Button>
          </div>
        )}
      </div>
    </li>
  )
}

function formatInterval(sec: number): string {
  if (sec < 60) return `${sec}s`
  if (sec < 3600) return `${Math.round(sec / 60)}m`
  return `${Math.round(sec / 3600)}h`
}

// WatcherDetail is the read-only view non-admins get when they open an
// auto-import: it surfaces the same config the edit form shows (query, agent,
// schedule, templates, status) without any way to change it.
function WatcherDetail({ w, agent, onBack }: { w: Watcher; agent?: Agent; onBack: () => void }) {
  return (
    <div className="flex flex-col gap-3">
      <DetailRow label="Source" value={w.source} />
      <DetailRow label="Query" mono value={w.query} />
      <DetailRow label="Schedule" value={`every ${formatInterval(w.interval_sec)}`} />
      <DetailRow label="Agent" value={agent ? agent.name : '(unassigned)'} />
      <DetailRow label="Auto-start" value={w.auto_start ? 'on — runs imports immediately' : 'off — imports wait in To Do'} />
      <DetailRow
        label="Reviewer"
        value={w.reviewer_id ? 'pinned to a specific member' : 'Auto — by the ticket’s Jira assignee'}
      />
      <DetailRow label="Status" value={w.enabled ? 'enabled' : 'disabled'} />
      {w.title_tmpl && <DetailRow label="Title template" mono value={w.title_tmpl} />}
      {w.prompt_tmpl && <DetailRow label="Prompt template" mono value={w.prompt_tmpl} />}
      <DetailRow label="Last run" value={w.last_run_at ? relative(w.last_run_at) : 'never run'} />
      {w.last_error && <DetailRow label="Last error" mono value={w.last_error} tone="error" />}

      <div className="mt-1 flex justify-end">
        <Button variant="secondary" size="sm" onClick={onBack}>Back</Button>
      </div>
    </div>
  )
}

function DetailRow({ label, value, mono, tone }: { label: string; value: string; mono?: boolean; tone?: 'error' }) {
  return (
    <div className="flex flex-col gap-1">
      <span className="text-[11px] font-medium uppercase tracking-wider text-muted-foreground/70">{label}</span>
      <span className={cn(
        'break-words text-sm',
        mono && 'rounded bg-muted px-2 py-1 font-mono text-xs',
        tone === 'error' && 'text-destructive',
      )}>
        {value}
      </span>
    </div>
  )
}
