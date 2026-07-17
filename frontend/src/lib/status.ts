import type { Task, TaskPriority } from '../api/client'

export type TaskStatus = Task['status']

// STATUS_ORDER drives the kanban columns. `failed` is deliberately not
// listed: it shares the running column visually (see TaskBoardPane)
// because a failed task is "tried to run, needs attention" — splitting
// it into a 5th column would crowd the board for a rare state.
export const STATUS_ORDER: TaskStatus[] = ['todo', 'running', 'review', 'done']

export const STATUS_CONFIG: Record<
  TaskStatus,
  {
    label: string
    iconColor: string
    columnBg: string
    dividerColor: string
    dotColor: string
  }
> = {
  todo:    { label: 'Todo',        iconColor: 'text-muted-foreground', columnBg: '',  dividerColor: 'bg-muted-foreground/40', dotColor: 'bg-muted-foreground' },
  running: { label: 'In Progress', iconColor: 'text-warning',          columnBg: '',  dividerColor: 'bg-warning',             dotColor: 'bg-warning' },
  review:  { label: 'In Review',   iconColor: 'text-info',             columnBg: '',  dividerColor: 'bg-info',                dotColor: 'bg-info' },
  done:    { label: 'Done',        iconColor: 'text-success',          columnBg: '',  dividerColor: 'bg-success',             dotColor: 'bg-success' },
  failed:  { label: 'Failed',      iconColor: 'text-destructive',      columnBg: '',  dividerColor: 'bg-destructive',         dotColor: 'bg-destructive' },
}

export const PRIORITY_CONFIG: Record<
  TaskPriority,
  { label: string; bars: number; color: string; badgeBg: string; badgeText: string }
> = {
  high:   { label: 'High',   bars: 3, color: 'text-destructive',      badgeBg: 'bg-destructive/10',      badgeText: 'text-destructive' },
  medium: { label: 'Medium', bars: 2, color: 'text-warning',          badgeBg: 'bg-warning/10',          badgeText: 'text-warning' },
  low:    { label: 'Low',    bars: 1, color: 'text-muted-foreground', badgeBg: 'bg-muted',               badgeText: 'text-muted-foreground' },
  p1:     { label: 'P1',     bars: 3, color: 'text-destructive',      badgeBg: 'bg-destructive/10',      badgeText: 'text-destructive' },
  p2:     { label: 'P2',     bars: 3, color: 'text-destructive',      badgeBg: 'bg-destructive/10',      badgeText: 'text-destructive' },
  p3:     { label: 'P3',     bars: 2, color: 'text-warning',          badgeBg: 'bg-warning/10',          badgeText: 'text-warning' },
  p4:     { label: 'P4',     bars: 1, color: 'text-muted-foreground', badgeBg: 'bg-muted',               badgeText: 'text-muted-foreground' },
}

// Priority display tiers shared by the board card and list row: high urgency
// gets a full badge, medium a colored dot, low/p4 no indicator at all.
export const LOUD_PRIORITIES = new Set<TaskPriority>(['high', 'p1', 'p2'])
export const QUIET_PRIORITIES = new Set<TaskPriority>(['medium', 'p3'])
