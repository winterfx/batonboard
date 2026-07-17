import type { Task } from '../api/client'

/** Format a task title: prefer "KEY · title" when an external key exists. */
export function formatTitle(task: Task): string {
  if (task.external_key && task.title && !task.title.startsWith(task.external_key)) {
    return `${task.external_key} · ${task.title}`
  }
  return task.title
}
