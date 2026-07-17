import { PRIORITY_CONFIG } from '../lib/status'
import type { TaskPriority } from '../api/client'

export function PriorityIcon({
  priority,
  className = '',
  inheritColor = false,
}: {
  priority: TaskPriority
  className?: string
  inheritColor?: boolean
}) {
  const cfg = PRIORITY_CONFIG[priority]
  return (
    <svg
      viewBox="0 0 16 16"
      className={`h-3.5 w-3.5 ${inheritColor ? '' : cfg.color} shrink-0 ${className}`}
      fill="currentColor"
    >
      {[0, 1, 2, 3].map((i) => (
        <rect
          key={i}
          x={1 + i * 4}
          width="3"
          rx="0.5"
          style={{
            y: 12 - (i + 1) * 3,
            height: (i + 1) * 3,
            opacity: i < cfg.bars ? 1 : 0.2,
          }}
        />
      ))}
    </svg>
  )
}
