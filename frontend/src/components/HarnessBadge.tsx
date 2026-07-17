import { cn } from '../lib/utils'

// HarnessBadge labels which agent CLI an agent runs on. Every agent gets a
// badge — claude and codex are peers, neither is an unmarked default.
export function HarnessBadge({
  harness,
  className,
}: {
  harness?: string
  className?: string
}) {
  return (
    <span
      className={cn(
        'shrink-0 rounded border border-border px-1 py-0 font-mono text-[9px] uppercase tracking-wide text-muted-foreground',
        className,
      )}
    >
      {harness || 'claude'}
    </span>
  )
}
