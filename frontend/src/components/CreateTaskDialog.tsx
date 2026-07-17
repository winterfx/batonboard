import { useEffect, useState } from 'react'
import { toast } from 'sonner'
import { Plus, Repeat } from 'lucide-react'
import { api, type Agent, type TaskPriority } from '../api/client'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogFooter,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Label } from '@/components/ui/label'
import {
  Select, SelectTrigger, SelectValue, SelectContent, SelectItem,
} from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { WatcherForm } from './WatcherForm'
import { cn } from '../lib/utils'

interface Props {
  agents: Agent[]
  isOpen: boolean
  onClose: () => void
  onCreated: () => void
  // Creating an auto-import (watcher) is admin-only, so the Auto-import tab is
  // shown only to the admin; everyone else just gets the plain task form.
  isAdmin: boolean
}

type Mode = 'new' | 'auto'

const MODE_TITLES: Record<Mode, string> = {
  new: 'Create task',
  auto: 'Auto-import',
}

export function CreateTaskDialog({ agents, isOpen, onClose, onCreated, isAdmin }: Props) {
  const [mode, setMode] = useState<Mode>('new')
  const [sources, setSources] = useState<string[]>([])

  // Sources only matter for the Auto-import tab. Fetch once when the
  // dialog opens; pre-fetching means the tab is responsive on first
  // click instead of flashing an empty <Select>. Skipped for non-admins,
  // who don't have the tab (and aren't allowed to read sources).
  useEffect(() => {
    if (!isOpen || !isAdmin) return
    api.listWatcherSources()
      .then(setSources)
      .catch((err) => {
        // Surface this loudly — silent empty dropdown means the user
        // can't tell whether the feature is broken or just empty.
        toast.error((err as Error)?.message || 'sources load failed (restart server?)')
      })
  }, [isOpen, isAdmin])

  // Non-admins can't create auto-imports, so pin them to the task form.
  const effectiveMode: Mode = isAdmin ? mode : 'new'

  return (
    <Dialog open={isOpen} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-sm sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>{MODE_TITLES[effectiveMode]}</DialogTitle>
        </DialogHeader>

        {isAdmin && (
          <div className="grid grid-cols-2 gap-1 rounded-lg bg-muted p-1">
            <ModeTab active={mode === 'new'} onClick={() => setMode('new')}>
              <Plus className="size-3.5" /> New
            </ModeTab>
            <ModeTab active={mode === 'auto'} onClick={() => setMode('auto')}>
              <Repeat className="size-3.5" /> Auto-import
            </ModeTab>
          </div>
        )}

        {effectiveMode === 'new' && <NewTaskForm agents={agents} onClose={onClose} onCreated={onCreated} />}
        {effectiveMode === 'auto' && (
          <WatcherForm
            sources={sources}
            agents={agents}
            editing={null}
            onCancel={onClose}
            onSaved={() => { onCreated(); setMode('new') }}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

function ModeTab({ active, children, onClick }: { active: boolean; children: React.ReactNode; onClick: () => void }) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        'inline-flex items-center justify-center gap-1.5 rounded-md px-3 py-1.5 text-xs font-medium transition-colors',
        active ? 'bg-card text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground',
      )}
    >
      {children}
    </button>
  )
}

function NewTaskForm({ agents, onClose, onCreated }: { agents: Agent[]; onClose: () => void; onCreated: () => void }) {
  const [title, setTitle] = useState('')
  const [description, setDescription] = useState('')
  const [priority, setPriority] = useState<TaskPriority | ''>('medium')
  const [agentID, setAgentID] = useState(() => agents[0]?.id ?? '')
  const [toTodo, setToTodo] = useState(false)
  const [submitting, setSubmitting] = useState(false)

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!title.trim()) { toast.error('title required'); return }
    setSubmitting(true)
    try {
      await api.createTask({
        title: title.trim(),
        description: description.trim() || undefined,
        priority: priority || undefined,
        assigned_agent_id: agentID || undefined,
        to_todo: agentID ? toTodo : undefined,
      })
      onCreated()
      setTitle(''); setDescription(''); setPriority('medium'); setToTodo(false)
    } catch (err) {
      toast.error((err as Error)?.message || 'create failed')
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <form onSubmit={submit} className="flex flex-col gap-4">
      <Field label="Title">
        <Input value={title} onChange={(e) => setTitle(e.target.value)} autoFocus />
      </Field>
      <Field label="Prompt / description (optional)">
        {/* The base Textarea auto-grows with content (field-sizing), so a
            pasted wall of text would blow the dialog past the viewport —
            cap it and scroll inside instead. break-words (not break-all)
            keeps long tokens from forcing a horizontal scroll without
            shattering normal words mid-syllable. */}
        <Textarea value={description} onChange={(e) => setDescription(e.target.value)} rows={6} className="max-h-64 overflow-y-auto break-words" />
      </Field>
      <Field label="Priority">
        <Select value={priority || 'none'} onValueChange={(v) => setPriority(!v || v === 'none' ? '' : (v as TaskPriority))}>
          <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="none">—</SelectItem>
            <SelectItem value="high">High</SelectItem>
            <SelectItem value="medium">Medium</SelectItem>
            <SelectItem value="low">Low</SelectItem>
          </SelectContent>
        </Select>
      </Field>
      {agents.length > 0 && (
        <Field label="Assign to agent (optional)">
          <Select value={agentID || 'none'} onValueChange={(v) => setAgentID(!v || v === 'none' ? '' : v)}>
            <SelectTrigger className="w-full">
              <SelectValue>{(v) => agentLabel(v, agents)}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="none">(unassigned — pick at Start)</SelectItem>
              {agents.map((a) => (
                <SelectItem key={a.id} value={a.id}>{a.name}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
      )}
      {agentID && (
        <label className="flex items-center justify-between gap-3 rounded-md border border-border px-3 py-2">
          <span className="flex flex-col">
            <span className="text-sm">Add to To Do without starting</span>
            <span className="text-xs text-muted-foreground">queue it with this agent; start it manually later</span>
          </span>
          <Switch checked={toTodo} onCheckedChange={setToTodo} aria-label="Add to To Do without starting" />
        </label>
      )}

      <DialogFooter>
        <Button type="button" variant="secondary" onClick={onClose} disabled={submitting}>Cancel</Button>
        <Button type="submit" disabled={submitting}>
          {submitting ? 'Creating…' : 'Create'}
        </Button>
      </DialogFooter>
    </form>
  )
}

function agentLabel(value: unknown, agents: Agent[]): string {
  if (typeof value !== 'string' || !value || value === 'none') {
    return '(unassigned — pick at Start)'
  }
  return agents.find((a) => a.id === value)?.name ?? value
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-1.5">
      <Label className="text-xs text-muted-foreground">{label}</Label>
      {children}
    </div>
  )
}
