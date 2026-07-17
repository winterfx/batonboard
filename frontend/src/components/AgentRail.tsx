import { useEffect, useState } from 'react'
import { Plus, LogOut, Server, Archive, Radio, Settings, Package, BookOpen, ChevronRight, Info, KeyRound } from 'lucide-react'
import { api, type Agent, type Me, type MarketplaceSource, type TeamRuntime } from '../api/client'
import type { RuntimeState } from '../hooks/useDashboardWS'
import { relative } from '../lib/time'
import { AgentAvatar } from './AgentAvatar'
import { HarnessBadge } from './HarnessBadge'
import { AgentDetailDialog } from './AgentDetailDialog'
import { ArchivedDialog } from './ArchivedDialog'
import { AddSourceDialog } from './AddSourceDialog'
import { SourcePluginsDialog } from './SourcePluginsDialog'
import { SettingsDialog } from './SettingsDialog'
import { WatchersDialog } from './WatchersDialog'
import { AboutDialog } from './AboutDialog'
import { Button } from '@/components/ui/button'
import {
  Popover, PopoverTrigger, PopoverContent,
} from '@/components/ui/popover'
import {
  Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupAction,
  SidebarGroupContent, SidebarGroupLabel, SidebarHeader, SidebarMenu,
  SidebarMenuAction, SidebarMenuButton, SidebarMenuItem, SidebarRail, SidebarTrigger,
} from '@/components/ui/sidebar'
import {
  Collapsible, CollapsibleTrigger, CollapsibleContent,
} from '@/components/ui/collapsible'
import { cn } from '../lib/utils'

// Per-section collapse state, persisted so a user's choice to fold away
// Runtimes/Marketplace survives reloads. Keyed independently from the
// whole-rail icon collapse (that's owned by SidebarProvider).
const SECTION_KEY = 'ot.railSections.v1'
type SectionKey = 'agents' | 'runtimes' | 'teamRuntimes' | 'marketplace'

function readSectionState(): Record<SectionKey, boolean> {
  const defaults: Record<SectionKey, boolean> = { agents: true, runtimes: true, teamRuntimes: false, marketplace: true }
  if (typeof window === 'undefined') return defaults
  try {
    const raw = localStorage.getItem(SECTION_KEY)
    if (!raw) return defaults
    return { ...defaults, ...JSON.parse(raw) }
  } catch {
    return defaults
  }
}

interface Props {
  me: Me
  agents: Agent[]
  runtimes: Map<string, RuntimeState>
  selectedAgentID: string | null
  onSelectAgent: (id: string | null) => void
  onCreateAgent: () => void
  onAgentDeleted?: () => void
  onLogout: () => void
  // Connectors is a full Dashboard view (the single write surface for plugin
  // credentials); read surfaces deep-link into it with a focus target.
  connectorsActive: boolean
  onOpenConnectors: (focus?: string) => void
  onShowGuide: () => void
  // Chat mode is active → the "Archived" button opens archived conversations
  // (via onOpenChatArchive) instead of the archived-tasks dialog, so the one
  // rail entry always matches the mode you're looking at.
  chatMode: boolean
  onOpenChatArchive: () => void
}

export function AgentRail({
  me, agents, runtimes, selectedAgentID, onSelectAgent, onCreateAgent, onAgentDeleted, onLogout,
  connectorsActive, onOpenConnectors, onShowGuide,
  chatMode, onOpenChatArchive,
}: Props) {
  const [detailAgent, setDetailAgent] = useState<Agent | null>(null)
  const [showArchived, setShowArchived] = useState(false)
  const [showSettings, setShowSettings] = useState(false)
  const [showAbout, setShowAbout] = useState(false)
  const [showWatchers, setShowWatchers] = useState(false)
  const [showAddSource, setShowAddSource] = useState(false)
  // The id (not the object) of the source whose detail dialog is open, so a
  // refreshSources() after sync/delete re-renders the dialog with live data.
  const [openSourceID, setOpenSourceID] = useState<string | null>(null)
  const [mktSources, setMktSources] = useState<MarketplaceSource[]>([])
  const [sections, setSections] = useState(readSectionState)

  const toggleSection = (key: SectionKey) => (open: boolean) => {
    setSections((prev) => {
      const next = { ...prev, [key]: open }
      try { localStorage.setItem(SECTION_KEY, JSON.stringify(next)) } catch { /* quota / disabled */ }
      return next
    })
  }

  const refreshSources = () => {
    api.listMarketplaceSources().then(setMktSources).catch(() => {})
  }
  useEffect(() => { refreshSources() }, [])

  // The clone for an add/sync runs in a server-side background goroutine, so
  // the create/sync request returns while the source is still 'pending' /
  // 'syncing'. Poll for the syncing → synced/error transition while any source
  // is mid-sync, and stop once they've all settled — otherwise the card (and
  // its detail dialog) sits at "syncing" until the next manual refresh.
  const anySyncing = mktSources.some(
    (s) => s.sync_status === 'syncing' || s.sync_status === 'pending',
  )
  useEffect(() => {
    if (!anySyncing) return
    const t = setInterval(refreshSources, 2000)
    return () => clearInterval(t)
  }, [anySyncing])

  // Other members' runtimes (read-only): fetched over REST and refreshed on a
  // slow poll — they're informational (is a teammate's runtime online?) and not
  // operable, so they don't ride the live dashboard WS.
  const [teamRuntimes, setTeamRuntimes] = useState<TeamRuntime[]>([])
  useEffect(() => {
    let alive = true
    const load = () => api.listTeamRuntimes()
      .then((rs) => { if (alive) setTeamRuntimes(rs) })
      .catch(() => {})
    load()
    const t = setInterval(load, 30_000)
    return () => { alive = false; clearInterval(t) }
  }, [])
  // Online-first ordering: a green dot up top reads as "ready to use" at a
  // glance. sort() is stable, so within each status group the original order
  // (insertion / API order) is preserved.
  const onlineFirst = <T extends { status: string }>(a: T, b: T) =>
    (b.status === 'online' ? 1 : 0) - (a.status === 'online' ? 1 : 0)
  const otherRuntimes = teamRuntimes.filter((r) => r.owner_id !== me.id).sort(onlineFirst)

  const runtimeList = Array.from(runtimes.values()).sort(onlineFirst)
  // Header badge: how many runtimes (mine + team) are online out of the total.
  const totalRuntimes = runtimeList.length + otherRuntimes.length
  const onlineRuntimes =
    runtimeList.filter((r) => r.status === 'online').length +
    otherRuntimes.filter((r) => r.status === 'online').length
  // The "Mine" chip on own runtimes only means something when the list mixes
  // in teammates' rows — solo users would see a constant-true badge.
  const showMineChip = otherRuntimes.length > 0

  return (
    <Sidebar collapsible="icon">
      <SidebarHeader>
        {/* Brand + the collapse toggle live together; collapsed (icon rail)
            they stack vertically so the toggle stays reachable to re-expand. */}
        <div className="flex items-center gap-1 group-data-[state=collapsed]:flex-col group-data-[state=collapsed]:gap-2">
          <button
            type="button"
            onClick={() => setShowAbout(true)}
            title="About open kanban"
            className="flex min-w-0 flex-1 items-center gap-2 rounded px-2 py-2 hover:bg-accent group-data-[state=collapsed]:flex-none group-data-[state=collapsed]:justify-center group-data-[state=collapsed]:px-0"
          >
            <img
              src={`${import.meta.env.BASE_URL}robot.png`}
              alt=""
              aria-hidden
              className="h-7 w-7 shrink-0 rounded object-cover"
            />
            <span className="truncate text-base font-bold text-foreground group-data-[state=collapsed]:hidden">
              open kanban
            </span>
          </button>
          <SidebarTrigger className="shrink-0 text-muted-foreground" aria-label="Toggle sidebar" />
        </div>
      </SidebarHeader>

      <SidebarContent>
        <Collapsible open={sections.agents} onOpenChange={toggleSection('agents')}>
        <SidebarGroup>
          <SidebarGroupLabel
            render={<CollapsibleTrigger />}
            className="group/trigger cursor-pointer text-[11px] font-medium uppercase tracking-wider text-muted-foreground/70 hover:bg-sidebar-accent/70 hover:text-sidebar-accent-foreground"
          >
            <ChevronRight className="mr-1 !size-3 shrink-0 stroke-[2.5] transition-transform duration-200 group-data-[panel-open]/trigger:rotate-90" />
            Agents
            <span className="ml-2 inline-flex items-center gap-1 rounded-full bg-muted px-2 py-0.5 text-[10px] font-semibold normal-case tracking-normal text-muted-foreground">
              {agents.length}
            </span>
          </SidebarGroupLabel>
          <SidebarGroupAction
            onClick={onCreateAgent}
            aria-label="New agent"
          >
            <Plus className="size-3.5" />
          </SidebarGroupAction>
          <CollapsibleContent>
          <SidebarGroupContent>
            <SidebarMenu>
              {agents.length === 0 ? (
                <p className="px-2 py-2 text-xs text-muted-foreground">
                  No agents yet. Click + to bind one.
                </p>
              ) : (
                agents.map((a) => {
                  const active = a.id === selectedAgentID
                  return (
                    <SidebarMenuItem key={a.id}>
                      {/* Click = filter the board by this agent (matching the
                          active highlight); details live behind the row action. */}
                      <SidebarMenuButton
                        isActive={active}
                        className={cn(
                          'h-auto py-2 relative',
                          active && 'bg-accent before:absolute before:inset-y-1 before:left-0 before:w-[3px] before:rounded-full before:bg-brand',
                        )}
                        onClick={() => onSelectAgent(active ? null : a.id)}
                        title={active ? 'Clear filter' : `Show ${a.name}'s tasks`}
                      >
                        <AgentAvatar name={a.name} seed={a.id} size={28} />
                        <span className="truncate text-sm font-medium text-foreground group-data-[state=collapsed]:hidden">
                          {a.name}
                        </span>
                        <HarnessBadge harness={a.harness} className="group-data-[state=collapsed]:hidden" />
                      </SidebarMenuButton>
                      <SidebarMenuAction
                        onClick={() => setDetailAgent(a)}
                        aria-label={`About ${a.name}`}
                        title="Agent details"
                        showOnHover
                        // The row is taller than the default menu item (h-auto
                        // py-2 + 28px avatar), so re-center the action instead
                        // of the component's fixed top offset.
                        className="top-1/2! -translate-y-1/2"
                      >
                        <Info className="size-3.5" />
                      </SidebarMenuAction>
                    </SidebarMenuItem>
                  )
                })
              )}
            </SidebarMenu>
          </SidebarGroupContent>
          </CollapsibleContent>
        </SidebarGroup>
        </Collapsible>

        <Collapsible open={sections.runtimes} onOpenChange={toggleSection('runtimes')}>
          <SidebarGroup>
            <SidebarGroupLabel
              render={<CollapsibleTrigger />}
              className="group/trigger cursor-pointer text-[11px] font-medium uppercase tracking-wider text-muted-foreground/70 hover:bg-sidebar-accent/70 hover:text-sidebar-accent-foreground"
            >
              <ChevronRight className="mr-1 !size-3 shrink-0 stroke-[2.5] transition-transform duration-200 group-data-[panel-open]/trigger:rotate-90" />
              Runtimes
              {totalRuntimes > 0 && (
                <span className="ml-2 inline-flex items-center gap-1 rounded-full bg-muted px-2 py-0.5 text-[10px] font-semibold normal-case tracking-normal text-muted-foreground">
                  <span className="h-1.5 w-1.5 rounded-full bg-success" />
                  {onlineRuntimes}/{totalRuntimes}
                </span>
              )}
            </SidebarGroupLabel>
            <SidebarGroupAction
              onClick={onShowGuide}
              aria-label="How to connect a runtime"
              title="How to connect a runtime"
            >
              <BookOpen className="size-3.5" />
            </SidebarGroupAction>
            <CollapsibleContent>
            <SidebarGroupContent>
              <SidebarMenu>
                {runtimeList.length === 0 && otherRuntimes.length === 0 ? (
                  <p className="px-2 py-1.5 text-xs text-muted-foreground">
                    No runtimes yet. Click the guide icon to connect one.
                  </p>
                ) : (
                  <>
                  {runtimeList.map((r) => (
                  <SidebarMenuItem key={r.runtime_id}>
                    <Popover>
                      <SidebarMenuButton
                        render={<PopoverTrigger />}
                        className="h-auto py-2"
                      >
                        <Server className="size-4 text-muted-foreground" />
                        <span className="flex-1 truncate text-base group-data-[state=collapsed]:hidden">
                          {r.name}
                        </span>
                        {showMineChip && (
                          <span className="shrink-0 rounded-full bg-muted px-1.5 py-0.5 text-[10px] font-semibold text-muted-foreground group-data-[state=collapsed]:hidden">
                            Mine
                          </span>
                        )}
                        <span
                          className={cn(
                            'h-1.5 w-1.5 shrink-0 rounded-full',
                            r.status === 'online' ? 'bg-success' : 'bg-muted-foreground/50',
                          )}
                        />
                      </SidebarMenuButton>
                      <PopoverContent side="right" align="start" className="w-80">
                        <RuntimeDetailContent runtime={r} />
                      </PopoverContent>
                    </Popover>
                  </SidebarMenuItem>
                  ))}
                  {otherRuntimes.map((r) => (
                  <SidebarMenuItem key={r.runtime_id}>
                    <Popover>
                      <SidebarMenuButton
                        render={<PopoverTrigger />}
                        className="h-auto py-2"
                      >
                        <Server className="size-4 text-muted-foreground" />
                        <span className="flex min-w-0 flex-1 flex-col group-data-[state=collapsed]:hidden">
                          <span className="truncate text-base leading-tight">{r.name}</span>
                          <span className="truncate text-[11px] text-muted-foreground">
                            {r.owner_name || r.owner_email}
                          </span>
                        </span>
                        <span
                          className={cn(
                            'h-1.5 w-1.5 shrink-0 rounded-full',
                            r.status === 'online' ? 'bg-success' : 'bg-muted-foreground/50',
                          )}
                        />
                      </SidebarMenuButton>
                      <PopoverContent side="right" align="start" className="w-80">
                        <RuntimeDetailContent runtime={r} ownerName={r.owner_name || r.owner_email} />
                      </PopoverContent>
                    </Popover>
                  </SidebarMenuItem>
                  ))}
                  </>
                )}
              </SidebarMenu>
            </SidebarGroupContent>
            </CollapsibleContent>
          </SidebarGroup>
          </Collapsible>

        <Collapsible open={sections.marketplace} onOpenChange={toggleSection('marketplace')}>
        <SidebarGroup>
          <SidebarGroupLabel
            render={<CollapsibleTrigger />}
            className="group/trigger cursor-pointer text-[11px] font-medium uppercase tracking-wider text-muted-foreground/70 hover:bg-sidebar-accent/70 hover:text-sidebar-accent-foreground"
          >
            <ChevronRight className="mr-1 !size-3 shrink-0 stroke-[2.5] transition-transform duration-200 group-data-[panel-open]/trigger:rotate-90" />
            Marketplace
          </SidebarGroupLabel>
          <SidebarGroupAction
            onClick={() => setShowAddSource(true)}
            aria-label="Add source"
          >
            <Plus className="size-3.5" />
          </SidebarGroupAction>
          <CollapsibleContent>
          <SidebarGroupContent>
            <SidebarMenu>
              {mktSources.length === 0 ? (
                <p className="px-2 py-1.5 text-xs text-muted-foreground">
                  No sources. Click + to add.
                </p>
              ) : (
                mktSources.map((src) => (
                  <SidebarMenuItem key={src.id}>
                    <SidebarMenuButton
                      className="h-auto py-1.5"
                      onClick={() => setOpenSourceID(src.id)}
                    >
                      {src.type === 'plugin' ? (
                        <Package className="size-4 text-muted-foreground" />
                      ) : (
                        <BookOpen className="size-4 text-muted-foreground" />
                      )}
                      <span className="flex-1 truncate text-sm group-data-[state=collapsed]:hidden">
                        {src.name}
                      </span>
                      <span
                        className={cn(
                          'h-1.5 w-1.5 shrink-0 rounded-full',
                          src.sync_status === 'synced' ? 'bg-success' :
                          src.sync_status === 'error' ? 'bg-destructive' :
                          src.sync_status === 'syncing' ? 'bg-info' :
                          'bg-muted-foreground/50',
                        )}
                      />
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))
              )}
            </SidebarMenu>
          </SidebarGroupContent>
          </CollapsibleContent>
        </SidebarGroup>
        </Collapsible>
      </SidebarContent>

      <SidebarFooter>
        {/* Everyone can view the shared auto-import pipeline; only the admin
            can edit it (the dialog renders read-only for non-admins). */}
        <Button
          variant="ghost"
          size="sm"
          onClick={() => setShowWatchers(true)}
          aria-label="Auto import"
          className="mx-2 justify-start gap-2 group-data-[state=collapsed]:mx-0 group-data-[state=collapsed]:justify-center"
        >
          <Radio className="size-4" />
          <span className="group-data-[state=collapsed]:hidden">Auto</span>
        </Button>
        <Button
          variant="ghost"
          size="sm"
          onClick={() => (chatMode ? onOpenChatArchive() : setShowArchived(true))}
          aria-label={chatMode ? 'Archived conversations' : 'Archived tasks'}
          className="mx-2 justify-start gap-2 group-data-[state=collapsed]:mx-0 group-data-[state=collapsed]:justify-center"
        >
          <Archive className="size-4" />
          <span className="group-data-[state=collapsed]:hidden">Archived</span>
        </Button>
        <Button
          variant="ghost"
          size="sm"
          onClick={() => onOpenConnectors()}
          aria-label="Connectors"
          aria-pressed={connectorsActive}
          className="mx-2 justify-start gap-2 group-data-[state=collapsed]:mx-0 group-data-[state=collapsed]:justify-center"
        >
          <KeyRound className="size-4" />
          <span className="group-data-[state=collapsed]:hidden">Connectors</span>
        </Button>
        <Button
          variant="ghost"
          size="sm"
          onClick={() => setShowSettings(true)}
          aria-label="Settings"
          className="mx-2 justify-start gap-2 group-data-[state=collapsed]:mx-0 group-data-[state=collapsed]:justify-center"
        >
          <Settings className="size-4" />
          <span className="group-data-[state=collapsed]:hidden">Settings</span>
        </Button>
        <div className="flex items-center justify-between gap-2 px-2 group-data-[state=collapsed]:justify-center">
          <span className="truncate text-sm text-muted-foreground group-data-[state=collapsed]:hidden">
            {me.email}
          </span>
          <Button
            variant="ghost"
            size="icon-sm"
            onClick={onLogout}
            aria-label="Log out"
            className="shrink-0"
          >
            <LogOut className="size-4" />
          </Button>
        </div>
      </SidebarFooter>

      <SidebarRail />

      <AgentDetailDialog
        agent={detailAgent ? agents.find((a) => a.id === detailAgent.id) ?? detailAgent : null}
        runtimes={runtimes}
        isOpen={!!detailAgent}
        onClose={() => setDetailAgent(null)}
        onDeleted={() => {
          if (detailAgent?.id === selectedAgentID) onSelectAgent(null)
          setDetailAgent(null)
          onAgentDeleted?.()
        }}
        onChanged={() => onAgentDeleted?.()}
      />

      <SettingsDialog
        isOpen={showSettings}
        onClose={() => setShowSettings(false)}
        isAdmin={me.is_admin ?? false}
      />

      <AboutDialog
        isOpen={showAbout}
        onClose={() => setShowAbout(false)}
      />

      <ArchivedDialog
        isOpen={showArchived}
        onClose={() => setShowArchived(false)}
        agents={agents}
      />

      <WatchersDialog
        isOpen={showWatchers}
        onClose={() => setShowWatchers(false)}
        agents={agents}
        isAdmin={me.is_admin ?? false}
      />

      <AddSourceDialog
        isOpen={showAddSource}
        onClose={() => setShowAddSource(false)}
        onCreated={refreshSources}
      />

      <SourcePluginsDialog
        source={mktSources.find((s) => s.id === openSourceID) ?? null}
        onClose={() => setOpenSourceID(null)}
        onChanged={refreshSources}
        onConfigureConnector={(focus) => { setOpenSourceID(null); onOpenConnectors(focus) }}
        connectorRuntimeID={runtimeList.find((r) => r.status === 'online')?.runtime_id}
      />
    </Sidebar>
  )
}

function RuntimeDetailContent({
  runtime, ownerName,
}: { runtime: RuntimeState; ownerName?: string }) {
  const online = runtime.status === 'online'
  return (
    <div className="flex flex-col gap-2.5">
      <div className="flex items-center gap-2.5">
        <div className="flex h-8 w-8 items-center justify-center rounded-md bg-muted">
          <Server className="size-4 text-muted-foreground" />
        </div>
        <div className="min-w-0 flex-1">
          <p className="truncate text-sm font-semibold">{runtime.name}</p>
          {ownerName && <p className="truncate text-[11px] text-muted-foreground">{ownerName}</p>}
          <p className="flex items-center gap-1.5 text-[11px]">
            <span className={cn(
              'h-1.5 w-1.5 rounded-full',
              online ? 'bg-success' : 'bg-muted-foreground/50',
            )} />
            <span className={online ? 'text-success' : 'text-muted-foreground'}>
              {online ? 'online' : 'offline'}
            </span>
            {runtime.last_seen_at && (
              <span className="text-muted-foreground">· {relative(runtime.last_seen_at)}</span>
            )}
          </p>
        </div>
      </div>

      {runtime.hostname && <DetailRow label="Host" value={runtime.hostname} mono />}
      <DetailRow label="Platform" value={`${runtime.os || '?'} / ${runtime.arch || '?'}`} />
      {runtime.daemon_version && (
        <div className="flex flex-col gap-0.5">
          <p className="text-[10px] uppercase tracking-wider text-muted-foreground">Daemon</p>
          <p className="break-all font-mono text-xs">
            {runtime.update_available
              ? `${runtime.daemon_version} → update to ${runtime.latest_version}`
              : runtime.daemon_version}
          </p>
          {runtime.update_available && runtime.install_command && (
            <code className="select-all break-all rounded bg-muted px-1.5 py-1 font-mono text-[11px] text-foreground">
              {runtime.install_command}
            </code>
          )}
        </div>
      )}

      {(runtime.capabilities || []).length > 0 && (
        <div className="flex flex-col gap-1">
          <p className="text-[10px] uppercase tracking-wider text-muted-foreground">CLIs detected</p>
          <div className="flex flex-wrap gap-1">
            {runtime.capabilities!.map((c) => (
              <span
                key={c.kind}
                className="inline-flex items-center gap-1 rounded bg-muted px-1.5 py-0.5 font-mono text-[11px]"
              >
                {c.kind}<span className="text-muted-foreground">@{c.version || '?'}</span>
              </span>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

function DetailRow({ label, value, mono }: { label: string; value: string; mono?: boolean }) {
  return (
    <div className="flex flex-col gap-0.5">
      <p className="text-[10px] uppercase tracking-wider text-muted-foreground">{label}</p>
      <p className={cn('break-all text-xs', mono && 'font-mono')}>{value}</p>
    </div>
  )
}

