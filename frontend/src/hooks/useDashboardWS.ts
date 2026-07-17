import { useEffect, useRef, useState } from 'react'
import type { Conversation, Task } from '../api/client'
import { BASE_PATH } from '../lib/base'

// Mirrors backend pkg/protocol.RuntimeState. Add fields here when the
// protocol grows.
export interface RuntimeState {
  runtime_id: string
  name: string
  hostname?: string
  os?: string
  arch?: string
  status: 'online' | 'offline'
  last_seen_at?: string
  capabilities?: { kind: string; version?: string; plugin_support?: boolean }[]
  daemon_version?: string
  latest_version?: string
  update_available?: boolean
  install_command?: string
}

export interface TaskEvent {
  task_id: string
  // 'idle' is a chat-mode batch-complete signal (stop the spinner); 'plan' is a
  // dispatcher allocation note; 'promoted' says a queued follow-up just left
  // the queue and started its own batch (content = its message id).
  kind: 'text' | 'thinking' | 'tool_use' | 'tool_result' | 'status' | 'error' | 'done' | 'plan' | 'idle' | 'promoted'
  content?: string
  name?: string
  status?: string
  meta?: unknown
  // Set instead of task_id when the event belongs to a chat-mode conversation
  // turn. The hook routes by conversation_id when present.
  conversation_id?: string
  message_id?: string
  // turn_id identifies one turn of a conversation. Parallel turns of the same
  // conversation stream concurrently; the UI groups live events into lanes by it.
  turn_id?: string
  // agent_id authoring the event (daemon-stamped); used to show which agent is
  // speaking while a turn streams, before the row is persisted with its author.
  agent_id?: string
}

type Frame = {
  type: string
  request_id?: string
  payload?: unknown
}

type Listener = (ev: TaskEvent) => void

function wsURL(): string {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${proto}//${window.location.host}${BASE_PATH}/ws/dashboard`
}

// useDashboardWS opens (and maintains) the dashboard WebSocket and surfaces
// runtime presence + task updates. Task event streams are pushed via the
// `subscribeTaskEvents` ref so consumers can subscribe without re-rendering
// on every token.
export function useDashboardWS(): {
  runtimes: Map<string, RuntimeState>
  tasks: Map<string, Task>
  conversations: Map<string, Conversation>
  deletedTaskIDs: Set<string>
  deletedConversationIDs: Set<string>
  connected: boolean
  subscribeTaskEvents: (taskID: string, fn: Listener) => () => void
  subscribeConversationEvents: (conversationID: string, fn: Listener) => () => void
  // Latest WS-derived running state per conversation. Absent = no event seen
  // this session; fall back to the list endpoint's `running` snapshot.
  conversationRunning: Map<string, boolean>
} {
  const [runtimes, setRuntimes] = useState<Map<string, RuntimeState>>(new Map())
  const [tasks, setTasks] = useState<Map<string, Task>>(new Map())
  const [conversations, setConversations] = useState<Map<string, Conversation>>(new Map())
  // Live per-conversation running state, driven by the conversation event
  // stream: any event = a batch is in flight, 'idle' = it drained (every
  // batch-terminal path emits idle). Only state CHANGES call setState, so
  // streaming tokens don't re-render the dashboard on every frame.
  const [conversationRunning, setConversationRunning] = useState<Map<string, boolean>>(new Map())
  const [deletedConversationIDs, setDeletedConversationIDs] = useState<Set<string>>(new Set())
  // Tombstone set. Dashboard's `tasks` state is seeded from /api/tasks and
  // never re-fetched on every WS frame, so a task_delete needs to remove the
  // row from both `liveTasks` AND that snapshot — otherwise the merge keeps
  // surfacing a ghost row that 404s on the next user action.
  const [deletedTaskIDs, setDeletedTaskIDs] = useState<Set<string>>(new Set())
  const [connected, setConnected] = useState(false)
  const listenersRef = useRef<Map<string, Set<Listener>>>(new Map())
  const convListenersRef = useRef<Map<string, Set<Listener>>>(new Map())

  useEffect(() => {
    let alive = true
    let ws: WebSocket | null = null
    let backoff = 500

    const connect = () => {
      if (!alive) return
      ws = new WebSocket(wsURL())

      ws.onopen = () => {
        setConnected(true)
        backoff = 500
      }

      ws.onmessage = (ev) => {
        let frame: Frame
        try { frame = JSON.parse(ev.data) } catch { return }
        if (frame.type === 'runtime_state' && frame.payload) {
          const rs = frame.payload as RuntimeState
          setRuntimes((prev) => { const n = new Map(prev); n.set(rs.runtime_id, rs); return n })
        } else if (frame.type === 'task_update' && frame.payload) {
          const t = frame.payload as Task
          setTasks((prev) => {
            const n = new Map(prev)
            // Always overwrite — including when archived_at flips
            // non-empty. Dashboard's mergedTasks filter on
            // `!archived_at` then removes the task from the board
            // immediately, without waiting for the next refresh round.
            n.set(t.id, t)
            return n
          })
        } else if (frame.type === 'task_delete' && frame.payload) {
          const { id } = frame.payload as { id: string }
          setTasks((prev) => { const n = new Map(prev); n.delete(id); return n })
          setDeletedTaskIDs((prev) => { const n = new Set(prev); n.add(id); return n })
        } else if (frame.type === 'conversation_update' && frame.payload) {
          const c = frame.payload as Conversation
          setConversations((prev) => { const n = new Map(prev); n.set(c.id, c); return n })
        } else if (frame.type === 'conversation_delete' && frame.payload) {
          const { id } = frame.payload as { id: string }
          setConversations((prev) => { const n = new Map(prev); n.delete(id); return n })
          setConversationRunning((prev) => {
            if (!prev.has(id)) return prev
            const n = new Map(prev); n.delete(id); return n
          })
          setDeletedConversationIDs((prev) => { const n = new Set(prev); n.add(id); return n })
        } else if (frame.type === 'task_event' && frame.payload) {
          const te = frame.payload as TaskEvent
          // Chat-mode events carry conversation_id; route them to conversation
          // listeners. Task events keep using task_id.
          if (te.conversation_id) {
            const convID = te.conversation_id
            const isRunning = te.kind !== 'idle'
            setConversationRunning((prev) => {
              if (prev.get(convID) === isRunning) return prev
              const n = new Map(prev); n.set(convID, isRunning); return n
            })
            const set = convListenersRef.current.get(convID)
            if (set) for (const fn of set) fn(te)
          } else {
            const set = listenersRef.current.get(te.task_id)
            if (set) for (const fn of set) fn(te)
          }
        }
      }

      ws.onclose = () => {
        setConnected(false)
        if (!alive) return
        const wait = Math.min(backoff, 5000)
        backoff *= 2
        setTimeout(connect, wait)
      }

      ws.onerror = () => {}
    }

    connect()
    return () => {
      alive = false
      ws?.close()
    }
  }, [])

  const subscribe = (map: Map<string, Set<Listener>>, key: string, fn: Listener) => {
    let set = map.get(key)
    if (!set) { set = new Set(); map.set(key, set) }
    set.add(fn)
    return () => {
      set!.delete(fn)
      if (set!.size === 0) map.delete(key)
    }
  }
  const subscribeTaskEvents = (taskID: string, fn: Listener) => subscribe(listenersRef.current, taskID, fn)
  const subscribeConversationEvents = (conversationID: string, fn: Listener) =>
    subscribe(convListenersRef.current, conversationID, fn)

  return {
    runtimes, tasks, conversations, deletedTaskIDs, deletedConversationIDs, connected,
    subscribeTaskEvents, subscribeConversationEvents, conversationRunning,
  }
}
