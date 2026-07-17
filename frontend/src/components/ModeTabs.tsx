import { cn } from '../lib/utils'

// ModeTabs is the top-level Tasks ⇄ Chat switch. Tasks (the kanban board) and
// Chat are sibling modes, so the switch lives next to the view title in each
// header. Chat is desktop-only, so this is only rendered when chat is enabled.
export function ModeTabs({
  active,
  onChange,
}: {
  active: 'board' | 'chat'
  onChange: (v: 'board' | 'chat') => void
}) {
  return (
    <div className="inline-flex items-center gap-0.5 rounded-md border-2 border-border p-0.5">
      {(['chat', 'board'] as const).map((v) => (
        <button
          key={v}
          onClick={() => onChange(v)}
          aria-pressed={active === v}
          className={cn(
            'rounded px-2.5 py-1 text-sm font-bold transition-colors',
            active === v ? 'bg-accent text-foreground' : 'text-muted-foreground hover:text-foreground',
          )}
        >
          {v === 'board' ? 'Tasks' : 'Chat'}
        </button>
      ))}
    </div>
  )
}
