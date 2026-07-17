import { useState } from 'react'
import { Wrench } from 'lucide-react'
import { classifyTool } from '../lib/toolTrail'

// Shared transcript helpers used by ChatPane (task chat) and ChatModeView
// (multi-agent chat). Both keep their own bubble renderers — the shapes of a
// persisted row differ — but the tool-run folding and token formatting are
// identical, so they live here once.

/** Minimal structural shape both panes' entries satisfy. */
export interface ToolLike {
  key: string
  data: { kind?: string; name?: string; meta?: unknown }
}

/** formatTokens renders a token count compactly: 1234 → "1.2k", 4_500_000 → "4.5M". */
export function formatTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`
  return String(n)
}

/** summarizeTools turns a tool run into a one-line headline: the number of
 *  steps plus the meaningful milestones (edited files, ran tests, opened a
 *  PR…). Pure local mechanics (read/grep/shell) just add to the step count. */
export function summarizeTools(items: ToolLike[]): { steps: number; milestones: string[] } {
  let steps = 0
  const counts = new Map<string, number>()
  for (const e of items) {
    if (e.data.kind !== 'tool_use') continue
    steps++
    const cls = classifyTool(e.data.name, e.data.meta)
    if (cls.milestone) counts.set(cls.label, (counts.get(cls.label) ?? 0) + 1)
  }
  const milestones = [...counts.entries()].map(([label, n]) => (n > 1 ? `${label} ×${n}` : label))
  return { steps, milestones }
}

export function toolHeadline(items: ToolLike[]): string {
  const { steps, milestones } = summarizeTools(items)
  return milestones.length > 0
    ? `${steps} ${steps === 1 ? 'step' : 'steps'} · ${milestones.slice(0, 3).join(' · ')}`
    : `${steps} ${steps === 1 ? 'step' : 'steps'}`
}

/** ToolFold is the collapsed summary row for a run of tool calls. The open
 *  state is uncontrolled after mount (initialized from defaultOpen), so a
 *  re-render — e.g. a new group streaming in behind it — never overrides a
 *  fold the user toggled by hand. */
export function ToolFold({ items, defaultOpen, children }: {
  items: ToolLike[]
  defaultOpen?: boolean
  children: React.ReactNode
}) {
  const [open, setOpen] = useState(defaultOpen ?? false)
  return (
    <details
      open={open}
      onToggle={(e) => setOpen((e.target as HTMLDetailsElement).open)}
      className="max-w-[95%]"
    >
      <summary className="flex cursor-pointer select-none items-center gap-1.5 text-xs text-muted-foreground/70 hover:text-muted-foreground">
        <Wrench className="size-3.5 shrink-0" />
        <span className="truncate">{toolHeadline(items)}</span>
      </summary>
      <div className="mt-2 flex flex-col gap-2 border-l-2 border-dashed border-border pl-3">
        {children}
      </div>
    </details>
  )
}
