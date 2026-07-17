import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api, type Agent, type Me, type Task, type TeamMember } from '../api/client'
import { useDashboardWS } from '../hooks/useDashboardWS'
import { AgentRail } from '../components/AgentRail'
import { ConnectorsPage } from '../components/ConnectorsPage'
import { TaskBoardPane } from '../components/TaskBoardPane'
import { ChatPane } from '../components/ChatPane'
import { ChatModeView } from '../components/ChatModeView'
import { CreateAgentDialog } from '../components/CreateAgentDialog'
import { CreateTaskDialog } from '../components/CreateTaskDialog'
import { OnboardingDialog } from '../components/OnboardingDialog'
import { DaemonUpdateDialog } from '../components/DaemonUpdateDialog'
import { SidebarProvider, SidebarInset } from '@/components/ui/sidebar'
import { TaskEventsContext } from '../lib/taskEventsContext'
import { TaskRail } from '../components/TaskRail'

export function DashboardPage({ me, onLogout }: { me: Me; onLogout: () => void }) {
  const {
    runtimes, tasks: liveTasks, conversations: liveConversations, deletedTaskIDs, deletedConversationIDs, connected,
    subscribeTaskEvents, subscribeConversationEvents, conversationRunning,
  } = useDashboardWS()
  const [agents, setAgents] = useState<Agent[]>([])
  const [tasks, setTasks] = useState<Task[]>([])
  const [members, setMembers] = useState<TeamMember[]>([])
  const [selectedTaskID, setSelectedTaskID] = useState<string | null>(null)
  const [agentFilter, setAgentFilter] = useState<string | null>(null)
  // Member scope for the board: 'me' (default), 'all', or a user id.
  // Other members' tasks render read-only — the backend owner-scopes
  // every mutation anyway, this just keeps the UI honest.
  const [memberFilter, setMemberFilter] = useState('me')

  // Member scope and agent filter compose freely — e.g. "all members,
  // assigned to PCT". The agent filter matches on assigned_agent_id, which is
  // meaningful across members (shared/public agents like PCT or Developer), so
  // it stays applied whatever the member scope is.
  const changeMemberFilter = useCallback((v: string) => {
    setMemberFilter(v)
  }, [])
  const changeAgentFilter = useCallback((id: string | null) => {
    setAgentFilter(id)
  }, [])
  const [showCreateAgent, setShowCreateAgent] = useState(false)
  const [showCreateTask, setShowCreateTask] = useState(false)
  const [refreshing, setRefreshing] = useState(true)
  // Chat is the primary workspace whenever this client supports it. Keep the
  // board as the fallback for clients where chat mode is unavailable.
  const [view, setView] = useState<'board' | 'chat' | 'connectors'>(() =>
    me.chat_enabled ? 'chat' : 'board',
  )
  // Deep-link target for the Connectors page (service id or env name) and the
  // view to return to when it closes.
  const [connectorsFocus, setConnectorsFocus] = useState<string | null>(null)
  const connectorsReturnView = useRef<'board' | 'chat'>('board')
  const openConnectors = useCallback((focus?: string) => {
    setConnectorsFocus(focus ?? null)
    setView((v) => {
      if (v === 'chat' || v === 'board') connectorsReturnView.current = v
      return 'connectors'
    })
  }, [])
  // AgentRail collapse is controlled here so opening a task chat can shrink it
  // to the icon strip (chat should own the width), then restore whatever the
  // user had when the chat closes. Manual toggles while a chat is open still
  // work — they just don't overwrite the remembered pre-chat state.
  const [railOpen, setRailOpen] = useState(true)
  const railOpenBeforeChat = useRef(true)
  // Bumped by the rail's "Archived" button while in chat mode to open the
  // archived-conversations dialog inside ChatModeView.
  const [chatArchiveTick, setChatArchiveTick] = useState(0)
  // Onboarding guide: opens automatically once for a user with no runtime, and
  // can be re-opened anytime from the runtimes rail (BookOpen action / empty state).
  const [onboardingOpen, setOnboardingOpen] = useState(false)
  const onboardingAutoShownRef = useRef(false)
  // Grace window after the WS connects: the server seeds a runtime snapshot
  // immediately on connect, so we wait briefly before concluding "no runtime"
  // to avoid flashing the onboarding dialog while the snapshot lands.
  const [snapshotSettled, setSnapshotSettled] = useState(false)
  useEffect(() => {
    if (!connected) { setSnapshotSettled(false); return }
    const t = setTimeout(() => setSnapshotSettled(true), 1000)
    return () => clearTimeout(t)
  }, [connected])
  useEffect(() => {
    if (snapshotSettled && runtimes.size === 0 && !onboardingAutoShownRef.current) {
      onboardingAutoShownRef.current = true
      setOnboardingOpen(true)
    }
  }, [snapshotSettled, runtimes])

  const refresh = useCallback(async () => {
    setRefreshing(true)
    try {
      const [a, t] = await Promise.all([api.listAgents(), api.listTasks(memberFilter)])
      setAgents(a)
      setTasks(t)
    } catch {
      // child toasts surface the user-facing errors
    } finally {
      setRefreshing(false)
    }
  }, [memberFilter])

  useEffect(() => { void refresh() }, [refresh])
  useEffect(() => { api.listTeamMembers().then(setMembers).catch(() => {}) }, [])

  // Deep-link: ?task=<id> opens that task's ChatPane on first load. The link
  // can point at a task outside the caller's review queue (a teammate shared
  // it), so once the scoped list has settled we fetch the task directly when
  // it isn't already present and stash it in extraTask — reads are org-wide.
  // Only fires once: subsequent navigation away from the task doesn't fight
  // the URL.
  const [extraTask, setExtraTask] = useState<Task | null>(null)
  const deepLinkAppliedRef = useRef(false)
  useEffect(() => {
    if (deepLinkAppliedRef.current || refreshing) return
    const id = new URLSearchParams(window.location.search).get('task')
    deepLinkAppliedRef.current = true
    if (!id) return
    setSelectedTaskID(id)
    if (!tasks.some((t) => t.id === id)) {
      api.getTask(id).then(setExtraTask).catch(() => {})
    }
  }, [refreshing, tasks])

  // A task belongs to its reviewer (the member who runs + acts on it); the
  // creator is provenance only. reviewerOf falls back to the creator when no
  // reviewer is set, then to the session user (defensive — WS frames carry
  // both ids).
  const reviewerOf = useCallback((t: Task) => t.reviewer_id || t.user_id || me.id, [me.id])
  const isMine = useCallback((t: Task) => reviewerOf(t) === me.id, [reviewerOf, me.id])
  // The reviewer can act on a task; the admin can act on anyone's (delete/move).
  // Kept separate from isMine, which still means "mine" for the "me" filter.
  const canEdit = useCallback((t: Task) => isMine(t) || !!me.is_admin, [isMine, me.is_admin])

  const mergedTasks = useMemo(() => {
    const map = new Map<string, Task>()
    for (const t of tasks) {
      // Skip rows the WS has already announced as deleted. `tasks` is the
      // /api/tasks snapshot and isn't re-fetched on each WS frame, so without
      // this tombstone check a deleted task would re-appear on every render.
      if (deletedTaskIDs.has(t.id)) continue
      map.set(t.id, t)
    }
    for (const [id, t] of liveTasks) {
      const existing = map.get(id)
      map.set(id, { ...existing, ...t } as Task)
    }
    return Array.from(map.values())
      // Archived tasks live in the Archived dialog, never the main board.
      // The list endpoint already filters them out; this is defense in
      // depth in case a task_update WS frame arrives for one mid-archive.
      .filter((t) => !t.archived_at)
      // Keep the board scoped to the member filter even as own-task WS
      // frames stream in (they'd otherwise leak my tasks into a view
      // that's pinned to someone else).
      .filter((t) => {
        if (memberFilter === 'all') return true
        if (memberFilter === 'me') return isMine(t)
        return reviewerOf(t) === memberFilter
      })
      .sort((a, b) => b.created_at.localeCompare(a.created_at))
  }, [tasks, liveTasks, deletedTaskIDs, memberFilter, isMine, reviewerOf])

  const filteredTasks = useMemo(() => {
    if (!agentFilter) return mergedTasks
    return mergedTasks.filter((t) => t.assigned_agent_id === agentFilter)
  }, [mergedTasks, agentFilter])

  // Resolve the open task from the board's scoped list first, then fall back to
  // a deep-linked task fetched outside that scope (extraTask). The fallback is
  // what lets a shared ?task= link render a teammate's task the board filter
  // would otherwise hide.
  const selectedTask = selectedTaskID
    ? mergedTasks.find((t) => t.id === selectedTaskID) ??
      (extraTask?.id === selectedTaskID ? extraTask : null)
    : null

  // Mirrors the render branch below: the task-chat split is showing. Collapse
  // the AgentRail to icons while it is, restore the pre-chat state after.
  const chatSplitOpen =
    !!selectedTask && !(view === 'chat' && me.chat_enabled)
  useEffect(() => {
    if (chatSplitOpen) {
      setRailOpen((prev) => {
        railOpenBeforeChat.current = prev
        return false
      })
    } else {
      setRailOpen(railOpenBeforeChat.current)
    }
  }, [chatSplitOpen])

  return (
    <SidebarProvider className="h-svh" open={railOpen} onOpenChange={setRailOpen}>
      <AgentRail
        me={me}
        agents={agents}
        runtimes={runtimes}
        selectedAgentID={agentFilter}
        onSelectAgent={changeAgentFilter}
        onCreateAgent={() => setShowCreateAgent(true)}
        onAgentDeleted={() => { void refresh() }}
        onLogout={onLogout}
        connectorsActive={view === 'connectors'}
        onOpenConnectors={openConnectors}
        onShowGuide={() => setOnboardingOpen(true)}
        chatMode={view === 'chat' && !!me.chat_enabled}
        onOpenChatArchive={() => setChatArchiveTick((t) => t + 1)}
      />
      <SidebarInset className="relative flex h-full flex-col overflow-hidden">
        <TaskEventsContext.Provider value={subscribeTaskEvents}>
        {refreshing && (
          <div className="pointer-events-none absolute inset-x-0 top-0 z-50 h-0.5 overflow-hidden">
            <div className="h-full w-1/3 animate-nav-progress-sweep bg-gradient-to-r from-transparent via-brand to-transparent" />
          </div>
        )}
        <DaemonUpdateDialog runtimes={runtimes} />
        <div className="relative flex min-h-0 min-w-0 flex-1 flex-row overflow-hidden">
        {view === 'chat' && me.chat_enabled ? (
          <ChatModeView
            agents={agents}
            runtimes={runtimes}
            liveConversations={liveConversations}
            deletedConversationIDs={deletedConversationIDs}
            subscribeConversationEvents={subscribeConversationEvents}
            conversationRunning={conversationRunning}
            onSwitchToBoard={() => setView('board')}
            archiveOpenTick={chatArchiveTick}
          />
        ) : view === 'connectors' ? (
          <ConnectorsPage
            runtimes={Array.from(runtimes.values()).map((r) => ({
              id: r.runtime_id,
              name: r.name || r.hostname || r.runtime_id,
              online: r.status === 'online',
            }))}
            focus={connectorsFocus}
            onClose={() => setView(me.chat_enabled ? connectorsReturnView.current : 'board')}
          />
        ) : selectedTask ? (
          // Chat-focus layout: the board demotes to a compact task rail and the
          // ChatPane takes the rest of the width. The full kanban squeezed into
          // a split reads as noise; the rail keeps "what else is in flight +
          // one-click task switching" without competing for attention.
          <>
            <TaskRail
              tasks={filteredTasks}
              agents={agents}
              selectedID={selectedTaskID}
              onSelect={setSelectedTaskID}
              onCloseChat={() => setSelectedTaskID(null)}
              onCreateTask={() => setShowCreateTask(true)}
            />
            <div className="min-w-0 flex-1">
              <ChatPane
                key={selectedTask.id}
                task={selectedTask}
                agents={agents}
                readOnly={!canEdit(selectedTask)}
                subscribeTaskEvents={subscribeTaskEvents}
                onChanged={refresh}
                onClose={() => setSelectedTaskID(null)}
              />
            </div>
          </>
        ) : (
          <div className="flex flex-1 flex-col min-w-0 overflow-hidden">
            <TaskBoardPane
              tasks={filteredTasks}
              agents={agents}
              me={me}
              members={members}
              memberFilter={memberFilter}
              onMemberFilter={changeMemberFilter}
              selectedID={selectedTaskID}
              onSelect={setSelectedTaskID}
              onCreateTask={() => setShowCreateTask(true)}
              onChanged={refresh}
              agentFilter={agentFilter}
              onAgentFilter={changeAgentFilter}
              chatEnabled={me.chat_enabled}
              onOpenChat={() => setView('chat')}
            />
          </div>
        )}
        </div>

        <CreateAgentDialog
          isOpen={showCreateAgent}
          onClose={() => setShowCreateAgent(false)}
          onSaved={() => { setShowCreateAgent(false); void refresh() }}
          runtimes={runtimes}
        />
        <CreateTaskDialog
          agents={agents}
          isOpen={showCreateTask}
          onClose={() => setShowCreateTask(false)}
          onCreated={() => { setShowCreateTask(false); void refresh() }}
          isAdmin={me.is_admin ?? false}
        />
        <OnboardingDialog
          isOpen={onboardingOpen}
          onClose={() => setOnboardingOpen(false)}
        />
        </TaskEventsContext.Provider>
      </SidebarInset>
    </SidebarProvider>
  )
}
