import { initials, colorsForKey } from '../lib/avatar'
import { cn } from '../lib/utils'

interface Props {
  name: string
  // seed selects the color; defaults to name. Pass agent.id so two
  // agents with short / similar names still get distinct colors.
  seed?: string
  size?: number
  status?: 'online' | 'offline' | 'busy'
  className?: string
}

export function AgentAvatar({ name, seed, size = 32, status, className }: Props) {
  const { bg, fg } = colorsForKey(seed ?? name)
  const dotSize = size < 24 ? 6 : 8
  return (
    <div
      className={cn('relative shrink-0', className)}
      style={{ width: size, height: size }}
    >
      <div
        className="flex h-full w-full items-center justify-center rounded-full font-semibold"
        style={{
          backgroundColor: bg,
          color: fg,
          fontSize: size < 24 ? 9 : 11,
          letterSpacing: '0.03em',
        }}
      >
        {initials(name)}
      </div>
      {status && (
        <span
          className={cn(
            'absolute -right-0.5 -bottom-0.5 rounded-full border-[1.5px] border-sidebar',
            status === 'online' && 'bg-success',
            status === 'busy' && 'bg-warning',
            status === 'offline' && 'bg-muted-foreground/40',
          )}
          style={{ width: dotSize, height: dotSize }}
        />
      )}
    </div>
  )
}
