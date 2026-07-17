import { Check, Minus } from 'lucide-react'
import { cn } from '../lib/utils'

/** Square multi-select indicator shared by board cards, columns and list rows.
 *  `partial` renders a "—" (some-but-not-all selected) state. */
export function CheckBox({ checked, partial, className }: {
  checked: boolean
  partial?: boolean
  className?: string
}) {
  return (
    <span
      className={cn(
        'flex size-4 shrink-0 items-center justify-center rounded border-2',
        checked || partial ? 'border-brand bg-brand text-brand-foreground' : 'border-border bg-card',
        className,
      )}
    >
      {checked && <Check className="size-3" strokeWidth={3} />}
      {!checked && partial && <Minus className="size-3" strokeWidth={3} />}
    </span>
  )
}
