import { useMemo, type ComponentType } from 'react'
import { Plug, Puzzle, FilePenLine, Terminal, Bot, AlertTriangle, MoreHorizontal } from 'lucide-react'
import { classifyTool, type ToolTier } from '../lib/toolTrail'
import { cn } from '../lib/utils'

// TaskTrail renders the "clue chain" for a task: the meaningful (external /
// side-effecting) tool calls in order, with runs of local mechanics (read,
// grep, shell) folded into a single muted marker. Built purely from the
// tool_use rows we already have — see lib/toolTrail.

export interface TrailSource {
  key: string
  kind?: string
  name?: string
  meta?: unknown
  content?: string
}

type TrailItem =
  | { type: 'tool'; tier: ToolTier; label: string; detail?: string; count: number; key: string }
  | { type: 'local'; count: number; key: string }
  | { type: 'error'; content: string; count: number; key: string }

const TIER_ICON: Record<ToolTier, ComponentType<{ className?: string }>> = {
  external: Plug,
  skill: Puzzle,
  mutate: FilePenLine,
  command: Terminal,
  subagent: Bot,
  local: MoreHorizontal,
}

const TIER_COLOR: Record<ToolTier, string> = {
  external: 'text-info',
  skill: 'text-brand',
  mutate: 'text-warning',
  command: 'text-muted-foreground',
  subagent: 'text-success',
  local: 'text-muted-foreground/60',
}

// Aggregate the per-call stream into a compact trail: identical actions are
// merged into one row with an ×N count (preserving first-occurrence order),
// and every local mechanical step (read / search / shell) rolls up into a
// single trailing total. This is what keeps it a "summary" rather than a
// reskinned raw log.
// A node on the timeline rail: the icon sits on an opaque chip that masks the
// vertical line, so the rail reads as connectors between steps. bg-popover
// matches the surface this trail is shown on (the card popover).
function Node({ icon: Icon, className }: { icon: ComponentType<{ className?: string }>; className?: string }) {
  return (
    <span className="relative z-10 flex size-4 shrink-0 items-center justify-center bg-popover">
      <Icon className={cn('size-3.5', className)} />
    </span>
  )
}

function buildTrail(items: TrailSource[]): TrailItem[] {
  const order: string[] = []
  const byKey = new Map<string, TrailItem>()
  let localTotal = 0

  const bump = (key: string, make: () => TrailItem) => {
    const existing = byKey.get(key)
    if (existing) { existing.count++; return }
    const item = make()
    byKey.set(key, item)
    order.push(key)
  }

  for (const it of items) {
    if (it.kind === 'tool_use') {
      const cls = classifyTool(it.name, it.meta)
      if (!cls.milestone) { localTotal++; continue }
      const key = `t|${cls.tier}|${cls.label}|${cls.detail ?? ''}`
      bump(key, () => ({ type: 'tool', tier: cls.tier, label: cls.label, detail: cls.detail, count: 1, key }))
    } else if (it.kind === 'error') {
      const content = (it.content || 'error').split('\n')[0]
      bump(`e|${content}`, () => ({ type: 'error', content, count: 1, key: `e|${content}` }))
    }
    // text / thinking / tool_result / status are conversation detail, not trail.
  }

  const out = order.map((k) => byKey.get(k)!)
  if (localTotal > 0) out.push({ type: 'local', count: localTotal, key: 'local-total' })
  return out
}

export function TaskTrail({ items, className }: { items: TrailSource[]; className?: string }) {
  const trail = useMemo(() => buildTrail(items), [items])
  const actions = trail.filter((t) => t.type !== 'local').length
  const localCount = trail.find((t) => t.type === 'local')?.count ?? 0

  if (trail.length === 0) return null

  return (
    <div className={cn('rounded-lg border border-border bg-muted/30 p-3', className)}>
      <div className="mb-2 flex items-center justify-between">
        <span className="text-[11px] font-semibold uppercase tracking-wider text-muted-foreground/70">Trail</span>
        <span className="text-[11px] tabular-nums text-muted-foreground/60">
          {actions > 0 ? `${actions} ${actions === 1 ? 'action' : 'actions'}` : 'explored only'}
        </span>
      </div>
      {actions === 0 ? (
        <p className="text-xs leading-relaxed text-muted-foreground">
          Only local work — {localCount} {localCount === 1 ? 'read/search/shell step' : 'reads · searches · shell'}.
          No external calls, commands, or file edits.
        </p>
      ) : (
      <ol className="relative flex flex-col gap-1.5">
        {/* Vertical rail that threads through the node icons, so the steps read
            as one flow rather than a flat list. Nodes mask it (bg-popover). */}
        <span aria-hidden className="absolute left-2 top-2 bottom-2 w-px bg-border" />
        {trail.map((t) => {
          if (t.type === 'local') {
            return (
              <li key={t.key} className="relative flex items-center gap-2 text-xs text-muted-foreground/60">
                <Node icon={MoreHorizontal} />
                <span>{t.count} local {t.count === 1 ? 'step' : 'steps'} (read · search · shell)</span>
              </li>
            )
          }
          if (t.type === 'error') {
            return (
              <li key={t.key} className="relative flex items-center gap-2 text-xs text-destructive">
                <Node icon={AlertTriangle} className="text-destructive" />
                <span className="min-w-0 flex-1 truncate">{t.content}</span>
                {t.count > 1 && <span className="shrink-0 tabular-nums text-muted-foreground/60">×{t.count}</span>}
              </li>
            )
          }
          return (
            <li key={t.key} className="relative flex items-center gap-2 text-xs">
              <Node icon={TIER_ICON[t.tier]} className={TIER_COLOR[t.tier]} />
              <span className="shrink-0 font-medium text-foreground">{t.label}</span>
              {t.detail && (
                <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-muted-foreground">{t.detail}</span>
              )}
              {t.count > 1 && <span className="shrink-0 tabular-nums text-muted-foreground/60">×{t.count}</span>}
            </li>
          )
        })}
      </ol>
      )}
    </div>
  )
}
