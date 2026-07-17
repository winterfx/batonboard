import { type ComponentType, useEffect, useMemo, useRef, useState } from 'react'
import {
  Boxes, CheckCircle2, CircleAlert, CircleDashed, Github, KeyRound, LineChart,
  Loader2, ShieldCheck, SquareKanban, X,
} from 'lucide-react'
import { toast } from 'sonner'
import {
  api,
  type CapabilityEnvReq,
  type CapabilityPlugin,
  type ConnectorValue,
  type MarketplaceSourcePlugin,
} from '../api/client'
import { serviceForEnvName } from '../lib/connectorCatalog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import {
  Select, SelectTrigger, SelectValue, SelectContent, SelectItem,
} from '@/components/ui/select'

// ConnectorsPage is the ONE place plugin credentials are set — and they are
// PERSONAL: each value is written into a 0600 file on the selected runtime's
// machine over the daemon WS. The server stores nothing and dispatches carry
// nothing; agents pick the values up locally at spawn, filtered to what each
// plugin declares.
//
// Deliberately variable-centric: a flat list of env vars, each showing which
// plugins use it and an inline input. Requirements aggregate over the union
// of INSTALLED plugins (runtime Discover — carries host preflight) and SYNCED
// marketplace plugins (sync-time-enriched manifests): installs are lazy in
// this system, so synced sources are what a dispatch may pull in, and
// credentials should be configurable before the first run — not after it
// fails.

interface EnvRow {
  name: string
  declared: boolean
  optional: boolean
  req?: CapabilityEnvReq
  plugins: string[]
  hostSource?: string // 'connectors' | 'claude-settings' | 'process-env'
}

function aggregateEnvRows(installed: CapabilityPlugin[], available: MarketplaceSourcePlugin[]): EnvRow[] {
  const env = new Map<string, EnvRow>()
  const touch = (name: string): EnvRow => {
    const row = env.get(name) ?? { name, declared: false, optional: true, plugins: [] }
    env.set(name, row)
    return row
  }
  for (const p of installed) {
    const reqByName = new Map<string, CapabilityEnvReq>()
    for (const r of p.requires?.env ?? []) reqByName.set(r.name, r)
    for (const check of p.preflight?.env ?? []) {
      const row = touch(check.name)
      row.declared = row.declared || check.declared
      if (check.declared && !check.optional) row.optional = false
      if (!row.req && reqByName.has(check.name)) row.req = reqByName.get(check.name)
      if (!row.plugins.includes(p.name)) row.plugins.push(p.name)
      if (check.satisfied && check.source && !row.hostSource) row.hostSource = check.source
    }
  }
  for (const p of available) {
    for (const r of p.requires?.env ?? []) {
      if (!r.name) continue
      const row = touch(r.name)
      row.declared = true
      if (!r.optional) row.optional = false
      if (!row.req) row.req = r
      if (!row.plugins.includes(p.name)) row.plugins.push(p.name)
    }
    for (const name of p.detectedEnv ?? []) {
      if ((p.requires?.env ?? []).some((r) => r.name === name || r.aliases?.includes(name))) continue
      const row = touch(name)
      if (!row.plugins.includes(p.name)) row.plugins.push(p.name)
    }
  }
  return Array.from(env.values())
}

// Catalog icon → component, for the group header. Unknown groups fall back
// to a generic box.
const SERVICE_ICON: Record<string, ComponentType<{ className?: string }>> = {
  kanban: SquareKanban,
  github: Github,
  chart: LineChart,
  shield: ShieldCheck,
}

// VarRow is one variable, laid out as a settings row: label + meta on the
// left, the value control on the right. The tri-state is shared with the
// marketplace read surface: 'missing' (required, no value), 'set' (holds a
// value), 'not set' (optional, no value).
function VarRow({
  runtimeID, row, isSet, highlighted, onSaved,
}: {
  runtimeID: string
  row: EnvRow
  isSet: boolean
  highlighted: boolean
  onSaved: () => void
}) {
  const [value, setValue] = useState('')
  const [busy, setBusy] = useState(false)
  const satisfied = isSet || !!row.hostSource
  const isSecret = (row.req?.type ?? 'secret') === 'secret'

  const save = async () => {
    if (!value.trim()) return
    setBusy(true)
    try {
      await api.setRuntimeConnector(runtimeID, row.name, value.trim())
      setValue('')
      toast.success(`${row.name} saved`)
      onSaved()
    } catch (err) {
      toast.error((err as Error)?.message || 'Save failed')
    } finally {
      setBusy(false)
    }
  }
  const remove = async () => {
    setBusy(true)
    try {
      await api.deleteRuntimeConnector(runtimeID, row.name)
      toast.success(`${row.name} cleared`)
      onSaved()
    } catch (err) {
      toast.error((err as Error)?.message || 'Clear failed')
    } finally {
      setBusy(false)
    }
  }

  return (
    <div
      data-connector={row.name}
      className={`flex flex-col gap-2.5 px-4 py-3.5 sm:flex-row sm:items-start ${highlighted ? 'bg-info/5' : ''}`}
    >
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <div className="flex items-center gap-2">
          {satisfied ? (
            <CheckCircle2 className="size-3.5 shrink-0 text-success" />
          ) : row.optional ? (
            <CircleDashed className="size-3.5 shrink-0 text-muted-foreground" />
          ) : (
            <CircleAlert className="size-3.5 shrink-0 text-warning" />
          )}
          <span className="truncate font-mono text-xs font-medium">{row.name}</span>
          {row.optional && row.declared && (
            <span className="rounded bg-muted px-1 text-[10px] text-muted-foreground">optional</span>
          )}
          {!row.declared && row.plugins.length > 0 && (
            <span className="rounded bg-muted px-1 text-[10px] text-muted-foreground" title="Referenced in a plugin's .mcp.json but not declared in its manifest">
              detected
            </span>
          )}
        </div>
        <div className="flex flex-col gap-0.5 pl-[22px] text-[11px] text-muted-foreground">
          <p>
            {row.plugins.length > 0
              ? <>used by <span className="font-medium text-foreground/80">{row.plugins.join(', ')}</span></>
              : 'no plugin currently uses this'}
            {row.hostSource && !isSet && <> · on host ({row.hostSource})</>}
          </p>
          {row.req?.description && (
            <p>
              {row.req.description}
              {row.req.helpUrl && (
                <>
                  {' · '}
                  <a href={row.req.helpUrl} target="_blank" rel="noreferrer" className="underline underline-offset-2 hover:text-foreground">
                    how to get one
                  </a>
                </>
              )}
            </p>
          )}
        </div>
      </div>
      <div className="flex shrink-0 items-center gap-2 pl-[22px] sm:w-72 sm:pl-0">
        <Input
          type={isSecret ? 'password' : 'text'}
          className="h-8 flex-1 text-xs"
          value={value}
          disabled={busy}
          onChange={(e) => setValue(e.target.value)}
          placeholder={isSet ? '•••••• — enter to replace' : 'Set value'}
          onKeyDown={(e) => { if (e.key === 'Enter') void save() }}
        />
        {value.trim() ? (
          <Button type="button" size="sm" className="h-8 shrink-0 px-2.5 text-xs" disabled={busy} onClick={() => void save()}>
            Save
          </Button>
        ) : isSet ? (
          <Button type="button" variant="ghost" size="sm" className="h-8 shrink-0 px-2 text-xs text-muted-foreground" disabled={busy} onClick={() => void remove()}>
            Clear
          </Button>
        ) : null}
      </div>
    </div>
  )
}

export interface ConnectorRuntime {
  id: string
  name: string
  online: boolean
}

interface Props {
  // The user's own runtimes. The store is per-machine, so the page operates
  // on one runtime at a time (selector shown only when there are several).
  runtimes: ConnectorRuntime[]
  // An env var name to scroll to and highlight — set by "Configure"
  // deep-links from read surfaces.
  focus?: string | null
  onClose: () => void
}

export function ConnectorsPage({ runtimes, focus, onClose }: Props) {
  const online = useMemo(() => runtimes.filter((r) => r.online), [runtimes])
  const [runtimeID, setRuntimeID] = useState<string | null>(null)
  const [plugins, setPlugins] = useState<CapabilityPlugin[] | null>(null)
  const [sourcePlugins, setSourcePlugins] = useState<MarketplaceSourcePlugin[] | null>(null)
  const [stored, setStored] = useState<ConnectorValue[]>([])
  const contentRef = useRef<HTMLDivElement>(null)

  // Pick/repair the target runtime; prefer keeping the current selection
  // while it stays online.
  useEffect(() => {
    setRuntimeID((cur) => (cur && online.some((r) => r.id === cur) ? cur : online[0]?.id ?? null))
  }, [online])

  const reloadStored = (id: string) => {
    api.listRuntimeConnectors(id).then((r) => setStored(r.values)).catch(() => setStored([]))
  }

  // Synced-source plugins are runtime-independent; fetch once per page open.
  useEffect(() => {
    let cancelled = false
    api.listMarketplaceSources()
      .then((sources) => Promise.allSettled(
        sources.filter((s) => s.sync_status === 'synced').map((s) => api.listSourcePlugins(s.id)),
      ))
      .then((results) => {
        if (cancelled) return
        setSourcePlugins(results.flatMap((r) => (r.status === 'fulfilled' ? r.value : [])))
      })
      .catch(() => { if (!cancelled) setSourcePlugins([]) })
    return () => { cancelled = true }
  }, [])

  useEffect(() => {
    if (!runtimeID) {
      setPlugins([])
      setStored([])
      return
    }
    let cancelled = false
    setPlugins(null)
    reloadStored(runtimeID)
    api.discoverCapabilities(runtimeID)
      .then((res) => {
        if (cancelled) return
        setPlugins([...res.global.plugins, ...res.project.plugins])
      })
      .catch(() => { if (!cancelled) setPlugins([]) })
    return () => { cancelled = true }
  }, [runtimeID])

  const storedNames = useMemo(() => new Set(stored.map((v) => v.name)), [stored])
  // Marketplace plugins already installed on the runtime would double-count;
  // the installed copy wins (it carries live host preflight).
  const availableOnly = useMemo(() => {
    const installedNames = new Set((plugins ?? []).map((p) => p.name))
    const seen = new Set<string>()
    return (sourcePlugins ?? []).filter((p) => {
      if (!p.name || installedNames.has(p.name) || seen.has(p.name)) return false
      seen.add(p.name)
      return true
    })
  }, [plugins, sourcePlugins])

  // All variables: requirement rows from plugins, plus stored values nothing
  // currently uses (still shown so they can be cleared).
  const rows = useMemo(() => {
    const map = new Map(aggregateEnvRows(plugins ?? [], availableOnly).map((r) => [r.name, r]))
    for (const v of stored) {
      if (!map.has(v.name)) {
        map.set(v.name, { name: v.name, declared: false, optional: true, plugins: [] })
      }
    }
    return Array.from(map.values())
  }, [plugins, availableOnly, stored])

  // Group variables that belong together — a service's credentials come as a
  // set (GRAFANA_API_KEY + GRAFANA_BASE_URL), so keep them in one card. The
  // key is the catalog service when known, else the name's prefix before the
  // first underscore. Groups with a required-and-missing member sort first;
  // members keep required-missing-first order within the card.
  const groups = useMemo(() => {
    const needs = (r: EnvRow) => !r.optional && !storedNames.has(r.name) && !r.hostSource
    type Group = { label: string; icon: ComponentType<{ className?: string }>; rows: EnvRow[] }
    const byKey = new Map<string, Group>()
    for (const r of rows) {
      const svc = serviceForEnvName(r.name)
      const key = svc?.id ?? (r.name.includes('_') ? r.name.slice(0, r.name.indexOf('_')) : r.name)
      const g: Group = byKey.get(key) ?? {
        label: svc?.label ?? key,
        icon: (svc && SERVICE_ICON[svc.icon]) || Boxes,
        rows: [],
      }
      g.rows.push(r)
      byKey.set(key, g)
    }
    const out = Array.from(byKey.entries()).map(([key, g]) => ({
      key,
      label: g.label,
      icon: g.icon,
      rows: g.rows.sort((a, b) => Number(needs(b)) - Number(needs(a)) || a.name.localeCompare(b.name)),
    }))
    const urgent = (g: { rows: EnvRow[] }) => (g.rows.some(needs) ? 0 : 1)
    return out.sort((a, b) => urgent(a) - urgent(b) || a.label.localeCompare(b.label))
  }, [rows, storedNames])

  // Deep-link focus: scroll the row into view once data is in.
  useEffect(() => {
    if (!focus || plugins === null || sourcePlugins === null) return
    requestAnimationFrame(() => {
      const el = contentRef.current?.querySelector(`[data-connector="${CSS.escape(focus)}"]`)
      el?.scrollIntoView({ block: 'center' })
    })
  }, [focus, plugins, sourcePlugins])

  return (
    <div className="flex h-full flex-1 flex-col overflow-y-auto" ref={contentRef}>
      <div className="sticky top-0 z-10 flex items-center gap-3 border-b bg-background/95 px-6 py-3 backdrop-blur">
        <KeyRound className="size-4 text-muted-foreground" />
        <h1 className="text-sm font-semibold">Connectors</h1>
        {online.length > 1 && runtimeID && (
          <Select value={runtimeID} onValueChange={(v) => v && setRuntimeID(v)}>
            <SelectTrigger className="ml-2 h-7 w-52 text-xs">
              <SelectValue placeholder="Runtime" />
            </SelectTrigger>
            <SelectContent>
              {online.map((r) => (
                <SelectItem key={r.id} value={r.id}>{r.name}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
        <Button variant="ghost" size="icon-sm" className="ml-auto" onClick={onClose} aria-label="Close connectors">
          <X className="size-4" />
        </Button>
      </div>

      <div className="mx-auto flex w-full max-w-3xl flex-col gap-4 px-6 py-6">
        <p className="mb-1 text-xs text-muted-foreground">
          Your personal plugin credentials. Values are stored in a
          permission-restricted file on the runtime's machine — never on the
          server — and injected into your agent runs, each plugin receiving
          only what it declares.
        </p>

        {online.length === 0 ? (
          <p className="rounded bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
            No online runtime — start your daemon to view and configure connectors.
          </p>
        ) : plugins === null || sourcePlugins === null || !runtimeID ? (
          <p className="flex items-center gap-2 rounded bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
            <Loader2 className="size-3 animate-spin" /> Scanning plugin requirements…
          </p>
        ) : groups.length === 0 ? (
          <p className="rounded bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
            No plugin — installed or from your synced marketplaces — declares
            credential requirements yet. Plugins declare them via a `requires`
            block in their plugin.json.
          </p>
        ) : (
          groups.map((g) => (
            <div key={g.key} className="overflow-hidden rounded-xl border border-border bg-card">
              <div className="flex items-center gap-2 border-b border-border/60 bg-muted/30 px-4 py-2.5">
                <g.icon className="size-4 shrink-0 text-muted-foreground" />
                <span className="text-sm font-medium">{g.label}</span>
                <span className="ml-auto text-[11px] text-muted-foreground">
                  {g.rows.filter((r) => storedNames.has(r.name) || r.hostSource).length}/{g.rows.length} set
                </span>
              </div>
              <div className="divide-y divide-border/60">
                {g.rows.map((row) => (
                  <VarRow
                    key={row.name}
                    runtimeID={runtimeID}
                    row={row}
                    isSet={storedNames.has(row.name)}
                    highlighted={focus === row.name}
                    onSaved={() => reloadStored(runtimeID)}
                  />
                ))}
              </div>
            </div>
          ))
        )}
      </div>
    </div>
  )
}
