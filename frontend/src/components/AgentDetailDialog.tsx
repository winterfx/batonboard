import { useState } from 'react'
import { toast } from 'sonner'
import { Trash2, Globe, Lock, Pencil } from 'lucide-react'
import { api, type Agent } from '../api/client'
import type { RuntimeState } from '../hooks/useDashboardWS'
import { relative } from '../lib/time'
import { AgentAvatar } from './AgentAvatar'
import { CreateAgentDialog } from './CreateAgentDialog'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogFooter,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { cn } from '../lib/utils'

interface Props {
  agent: Agent | null
  runtimes: Map<string, RuntimeState>
  isOpen: boolean
  onClose: () => void
  onDeleted?: () => void
  // onChanged fires after a non-destructive edit (e.g. visibility toggle) so
  // the caller can re-fetch the agent list.
  onChanged?: () => void
}

export function AgentDetailDialog({ agent, runtimes, isOpen, onClose, onDeleted, onChanged }: Props) {
  const [showDelete, setShowDelete] = useState(false)
  const [showEdit, setShowEdit] = useState(false)
  const [togglingVis, setTogglingVis] = useState(false)

  if (!agent) return null

  const isPublic = agent.visibility === 'public'
  const toggleVisibility = async () => {
    const next = isPublic ? 'private' : 'public'
    setTogglingVis(true)
    try {
      await api.setAgentVisibility(agent.id, next)
      toast.success(next === 'public' ? `${agent.name} is now public.` : `${agent.name} is now private.`)
      onChanged?.()
    } catch (err) {
      toast.error((err as Error)?.message || 'failed to change visibility')
    } finally {
      setTogglingVis(false)
    }
  }

  const prefRt = agent.preferred_runtime_id ? runtimes.get(agent.preferred_runtime_id) : undefined
  const prefOnline = prefRt?.status === 'online'
  const runtimeLabel = agent.preferred_runtime_id
    ? prefRt?.name || agent.preferred_runtime_id.slice(0, 8)
    : 'Any online runtime'

  return (
    <>
      <Dialog open={isOpen} onOpenChange={(open) => { if (!open) onClose() }}>
        <DialogContent className="sm:max-w-xl max-h-[90vh] overflow-y-auto">
          <DialogHeader>
            <div className="flex items-center gap-3">
              <AgentAvatar name={agent.name} seed={agent.id} size={36} status={prefOnline ? 'online' : 'offline'} />
              <div className="min-w-0 flex-1">
                <DialogTitle>{agent.name}</DialogTitle>
                <p className="mt-0.5 text-xs text-muted-foreground">
                  {runtimeLabel}
                  {agent.visibility === 'public' && <Badge className="ml-1.5">public</Badge>}
                  {!agent.owned && <Badge className="ml-1.5">shared</Badge>}
                  {agent.is_default && <Badge className="ml-1.5">default</Badge>}
                </p>
              </div>
            </div>
          </DialogHeader>

          <div className="space-y-4">
            {agent.description && (
              <p className="text-xs text-muted-foreground">{agent.description}</p>
            )}

            <div className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2 text-xs">
              <span className="text-[10px] uppercase tracking-wider text-muted-foreground self-center">Preferred runtime</span>
              <span>{runtimeLabel}</span>

              <span className="text-[10px] uppercase tracking-wider text-muted-foreground self-center">Harness</span>
              <span className="font-mono">{agent.harness ?? 'claude'}</span>

              {agent.model && (
                <>
                  <span className="text-[10px] uppercase tracking-wider text-muted-foreground self-center">Model</span>
                  <span className="font-mono">{agent.model}</span>
                </>
              )}

              <span className="text-[10px] uppercase tracking-wider text-muted-foreground self-center">Created</span>
              <span>{relative(agent.created_at)}</span>
            </div>

            <div>
              <p className="mb-1.5 text-[10px] uppercase tracking-wider text-muted-foreground">Capabilities</p>
              {agent.capabilities.length === 0 ? (
                <p className="text-xs text-muted-foreground italic">No plugins declared.</p>
              ) : (
                <div className="flex flex-wrap gap-1.5">
                  {agent.capabilities.map((c) => (
                    <span key={c} className="rounded-md border border-border bg-muted/50 px-2 py-0.5 font-mono text-[11px]">
                      {c}
                    </span>
                  ))}
                </div>
              )}
            </div>
          </div>

          {agent.owned && (
            <DialogFooter className="gap-2 sm:justify-start">
              <Button
                type="button"
                variant="secondary"
                size="sm"
                onClick={() => setShowEdit(true)}
              >
                <Pencil className="size-3.5" /> Edit
              </Button>
              <Button
                type="button"
                variant="secondary"
                size="sm"
                onClick={toggleVisibility}
                disabled={togglingVis}
              >
                {isPublic ? <Lock className="size-3.5" /> : <Globe className="size-3.5" />}
                {togglingVis
                  ? 'Saving…'
                  : isPublic ? 'Make private' : 'Make public'}
              </Button>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => setShowDelete(true)}
                className="text-destructive hover:bg-destructive/10 hover:text-destructive"
              >
                <Trash2 className="size-3.5" /> Delete
              </Button>
            </DialogFooter>
          )}
        </DialogContent>
      </Dialog>

      <CreateAgentDialog
        agent={agent}
        isOpen={showEdit}
        onClose={() => setShowEdit(false)}
        onSaved={() => {
          setShowEdit(false)
          toast.success(`Saved ${agent.name}.`)
          onChanged?.()
        }}
        runtimes={runtimes}
      />

      {showDelete && (
        <DeleteAgentDialog
          agent={agent}
          onClose={() => setShowDelete(false)}
          onDeleted={() => {
            setShowDelete(false)
            onClose()
            onDeleted?.()
          }}
        />
      )}
    </>
  )
}

function DeleteAgentDialog({
  agent, onClose, onDeleted,
}: { agent: Agent; onClose: () => void; onDeleted: () => void }) {
  const [submitting, setSubmitting] = useState(false)

  const submit = async () => {
    setSubmitting(true)
    try {
      await api.deleteAgent(agent.id)
      toast.success(`Deleted ${agent.name}.`)
      onDeleted()
    } catch (err) {
      toast.error((err as Error)?.message || 'delete failed')
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Delete agent</DialogTitle>
        </DialogHeader>
        <div className="space-y-3 text-sm">
          <p>
            Permanently delete <span className="font-semibold">{agent.name}</span>?
          </p>
          <p className="text-xs text-muted-foreground">
            You can only delete an agent once all of its tasks are archived (or
            deleted) — otherwise the delete is blocked.
          </p>
        </div>

        <DialogFooter>
          <Button type="button" variant="secondary" onClick={onClose} disabled={submitting}>Cancel</Button>
          <Button type="button" variant="destructive" onClick={submit} disabled={submitting}>
            {submitting ? 'Deleting…' : 'Delete'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function Badge({ className, children }: { className?: string; children: React.ReactNode }) {
  return (
    <span className={cn('inline-block rounded bg-brand/15 px-1.5 py-0 text-[10px] font-medium text-brand', className)}>
      {children}
    </span>
  )
}
