import { createContext, useContext } from 'react'
import type { TaskEvent } from '../hooks/useDashboardWS'

// Client-side fan-out of the dashboard WS task_event stream. The server pushes
// every event regardless of listeners, so subscribing per-card is free — this
// context just spares threading subscribeTaskEvents through the board tree.
type Subscribe = (taskID: string, fn: (ev: TaskEvent) => void) => () => void

export const TaskEventsContext = createContext<Subscribe | null>(null)

export function useTaskEvents(): Subscribe | null {
  return useContext(TaskEventsContext)
}
