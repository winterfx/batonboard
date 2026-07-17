import { useDraggable } from '@dnd-kit/core'
import type { Agent, Task } from '../api/client'
import { TaskCard } from './TaskCard'
import { cn } from '../lib/utils'

interface Props {
  task: Task
  agent: Agent | undefined
  owner?: { id: string; name: string }
  selected: boolean
  onClick: () => void
  disabled: boolean
  isDragging: boolean
  style?: React.CSSProperties
  selectable?: boolean
}

export function DraggableCard({ task, agent, owner, selected, onClick, disabled, isDragging, style, selectable }: Props) {
  const { attributes, listeners, setNodeRef } = useDraggable({
    id: task.id,
    disabled,
  })

  return (
    <div
      ref={setNodeRef}
      {...listeners}
      {...attributes}
      className={cn(isDragging && 'opacity-30')}
      style={style}
    >
      <TaskCard
        task={task}
        agent={agent}
        owner={owner}
        selected={selected}
        onClick={onClick}
        selectable={selectable}
        grabbable={!disabled}
      />
    </div>
  )
}
