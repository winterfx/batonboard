import { useEffect, useState } from 'react'
import { Check, ChevronDown } from 'lucide-react'
import { api, type TeamMember } from '../api/client'
import { AgentAvatar } from './AgentAvatar'
import {
  Popover, PopoverTrigger, PopoverContent,
} from '@/components/ui/popover'
import { cn } from '../lib/utils'

interface Props {
  value: string
  onChange: (id: string) => void
  // When set, an explicit "none" choice is offered and an empty value is left
  // empty instead of defaulting to the session user. Used by the auto-import
  // form, where an empty reviewer means "route by the ticket's Jira assignee".
  allowNone?: boolean
  noneLabel?: string
  // Sub-line shown under noneLabel in the dropdown, explaining the choice.
  noneHint?: string
}

/** Display name for a member; strips the dev-login "name (email)" noise. */
function memberLabel(m: TeamMember): string {
  const name = (m.name || '').replace(`(${m.email})`, '').trim()
  return name || m.email
}

// MemberSelect is a single-pick of one team member, used to choose a task's
// reviewer — the member whose runtime runs the task and who reviews it. The
// session user is included and pre-selected (self-review is the default); the
// reviewer is required, so there is no "none" option.
export function MemberSelect({
  value,
  onChange,
  allowNone = false,
  noneLabel = 'Auto',
  noneHint = 'Route to the ticket’s Jira assignee; unmatched assignees park in todo for manual assignment.',
}: Props) {
  const [members, setMembers] = useState<TeamMember[]>([])
  const [meID, setMeID] = useState('')
  const [open, setOpen] = useState(false)

  useEffect(() => {
    Promise.all([api.listTeamMembers(), api.me()])
      .then(([all, me]) => {
        setMeID(me.id)
        // Session user first (shown as "me"), then the rest.
        setMembers([...all.filter((m) => m.id === me.id), ...all.filter((m) => m.id !== me.id)])
        // Reviewer normally defaults to self — preselect me when unset. When
        // allowNone, an empty value is meaningful (route by assignee), so leave it.
        if (!value && !allowNone) onChange(me.id)
      })
      .catch(() => {})
    // Mount-only: a one-shot default selection.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const selected = members.find((m) => m.id === value)
  const labelFor = (m: TeamMember) => (m.id === meID ? `${memberLabel(m)} (me)` : memberLabel(m))

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        className={cn(
          'flex h-9 w-full items-center gap-1.5 rounded-md border border-input bg-transparent px-3 py-1 text-sm',
          'hover:bg-accent/50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring',
        )}
      >
        {selected ? (
          <span className="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden text-left">
            <AgentAvatar name={memberLabel(selected)} seed={selected.id} size={16} />
            <span className="truncate">{labelFor(selected)}</span>
          </span>
        ) : (
          <span className="flex-1 truncate text-left text-muted-foreground">
            {allowNone ? noneLabel : 'Select reviewer…'}
          </span>
        )}
        <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" />
      </PopoverTrigger>
      <PopoverContent align="start" className="max-h-64 w-64 overflow-y-auto p-1">
        {allowNone && (
          <button
            type="button"
            onClick={() => { onChange(''); setOpen(false) }}
            className="flex w-full items-center gap-2.5 rounded px-2 py-1.5 text-left hover:bg-accent"
          >
            <span className="flex size-4 shrink-0 items-center justify-center">
              {!value && <Check className="size-3.5 text-brand" strokeWidth={3} />}
            </span>
            <span className="min-w-0 flex-1">
              <span className="block truncate text-sm">{noneLabel}</span>
              {noneHint && (
                <span className="block text-xs text-muted-foreground">{noneHint}</span>
              )}
            </span>
          </button>
        )}
        {members.length === 0 ? (
          <p className="px-2 py-2 text-xs text-muted-foreground">No members.</p>
        ) : (
          members.map((m) => {
            const checked = m.id === value
            return (
              <button
                key={m.id}
                type="button"
                onClick={() => { onChange(m.id); setOpen(false) }}
                className="flex w-full items-center gap-2.5 rounded px-2 py-1.5 text-left hover:bg-accent"
              >
                <span className="flex size-4 shrink-0 items-center justify-center">
                  {checked && <Check className="size-3.5 text-brand" strokeWidth={3} />}
                </span>
                <AgentAvatar name={memberLabel(m)} seed={m.id} size={22} />
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-sm">{labelFor(m)}</span>
                  {m.name && m.name !== m.email && (
                    <span className="block truncate text-xs text-muted-foreground">{m.email}</span>
                  )}
                </span>
              </button>
            )
          })
        )}
      </PopoverContent>
    </Popover>
  )
}
