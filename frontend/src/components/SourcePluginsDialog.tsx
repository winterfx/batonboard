import { useEffect, useMemo, useState } from 'react'
import { toast } from 'sonner'
import {
  Package, RefreshCw, Trash2, AlertCircle, CheckCircle2, Loader2, Sparkles, Terminal, Bot, KeyRound,
  CircleAlert, CircleDashed, ArrowRight,
} from 'lucide-react'
import {
  api, ApiError,
  type ConnectorValue, type MarketplaceSource, type MarketplaceSourcePlugin,
} from '../api/client'
import { relative } from '../lib/time'
import { fieldForEnvName, serviceByID, serviceForEnvName, type ConnectorService } from '../lib/connectorCatalog'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Spinner } from '@/components/ui/spinner'

interface Props {
  source: MarketplaceSource | null
  onClose: () => void
  onChanged?: () => void
  // Deep-link into the Connectors dialog (the single write surface),
  // focused on a service id or env name. This dialog only shows status.
  onConfigureConnector?: (focus: string) => void
  // The runtime whose personal connector store supplies requirement
  // statuses (the user's first online runtime). undefined → statuses
  // render as missing.
  connectorRuntimeID?: string
}

// Detail view for one sidebar marketplace source: what plugins (and the
// skills / commands / agents inside them) the repo offers, straight from its
// cloned marketplace.json. Sync and Delete live here too, so the row click
// in the rail is the single entry point for everything about a source.
export function SourcePluginsDialog({
  source, onClose, onChanged, onConfigureConnector, connectorRuntimeID,
}: Props) {
  const [plugins, setPlugins] = useState<MarketplaceSourcePlugin[] | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [syncing, setSyncing] = useState(false)
  // Team-stored connector values, to mark each requirement filled/missing.
  const [stored, setStored] = useState<ConnectorValue[]>([])
  // Env-probe results from the runtime: name → source for every requirement
  // the daemon host can already satisfy some other way (claude settings.json
  // env block, daemon process env). Without this, a token configured in
  // settings.json shows "not set" even though a spawned agent would see it.
  const [probed, setProbed] = useState<Map<string, string>>(new Map())

  const sourceID = source?.id
  const syncStatus = source?.sync_status

  useEffect(() => {
    if (!sourceID || !connectorRuntimeID) {
      setStored([])
      return
    }
    api.listRuntimeConnectors(connectorRuntimeID)
      .then((r) => setStored(r.values))
      .catch(() => setStored([]))
  }, [sourceID, connectorRuntimeID])

  useEffect(() => {
    if (!plugins || !connectorRuntimeID) {
      setProbed(new Map())
      return
    }
    const names = new Set<string>()
    for (const p of plugins) {
      for (const g of pluginRequirementGroups(p)) {
        for (const e of g.entries) {
          names.add(e.name)
          for (const a of e.aliases ?? []) names.add(a)
        }
      }
    }
    if (names.size === 0) {
      setProbed(new Map())
      return
    }
    let cancelled = false
    api.probeRuntimeEnv(connectorRuntimeID, Array.from(names))
      .then((r) => {
        if (cancelled) return
        setProbed(new Map(
          r.results.filter((p) => p.satisfied).map((p) => [p.name, p.source ?? '']),
        ))
      })
      .catch(() => { if (!cancelled) setProbed(new Map()) })
    return () => { cancelled = true }
  }, [plugins, connectorRuntimeID])

  useEffect(() => {
    if (!sourceID || syncStatus !== 'synced') {
      setPlugins(null)
      setError(null)
      return
    }
    let cancelled = false
    setLoading(true)
    setError(null)
    api.listSourcePlugins(sourceID)
      .then((list) => { if (!cancelled) setPlugins(list) })
      .catch((err) => {
        if (cancelled) return
        // A source that lost its clone (e.g. server restarted with a fresh
        // volume) reports source_not_synced — nudge toward Sync instead of
        // showing a raw error code.
        if (err instanceof ApiError && err.code === 'source_not_synced') {
          setError(null)
          setPlugins(null)
        } else {
          setError((err as Error)?.message || 'Failed to load plugins')
        }
      })
      .finally(() => { if (!cancelled) setLoading(false) })
    return () => { cancelled = true }
  }, [sourceID, syncStatus])

  const handleSync = async () => {
    if (!source) return
    setSyncing(true)
    try {
      await api.syncMarketplaceSource(source.id)
      toast.success('Sync complete')
    } catch (err) {
      toast.error((err as Error)?.message || 'Sync failed')
    } finally {
      setSyncing(false)
      onChanged?.()
    }
  }

  const handleDelete = async () => {
    if (!source) return
    try {
      await api.deleteMarketplaceSource(source.id)
      toast.success('Source removed')
      onChanged?.()
      onClose()
    } catch (err) {
      toast.error((err as Error)?.message || 'Delete failed')
    }
  }

  return (
    <Dialog open={!!source} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Package className="size-4 text-muted-foreground" />
            {source?.name}
          </DialogTitle>
        </DialogHeader>

        {source && (
          <div className="space-y-3">
            <div className="space-y-0.5">
              <p className="truncate font-mono text-xs text-muted-foreground">{source.git_url}</p>
              <div className="flex items-center gap-2 text-xs text-muted-foreground">
                <SyncBadge status={source.sync_status} error={source.sync_error} />
                {source.last_synced_at && (
                  <>
                    <span aria-hidden="true">·</span>
                    <span>synced {relative(source.last_synced_at)}</span>
                  </>
                )}
              </div>
            </div>

            {source.sync_status === 'error' && source.sync_error && (
              <div className="flex items-start gap-2 rounded border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive">
                <AlertCircle className="size-3.5 shrink-0" />
                <pre className="whitespace-pre-wrap font-mono">{source.sync_error}</pre>
              </div>
            )}

            {source.sync_status !== 'synced' && source.sync_status !== 'error' && (
              <p className="py-6 text-center text-xs text-muted-foreground">
                Source not synced yet — plugins show up after the first sync.
              </p>
            )}

            {loading && (
              <div className="flex items-center gap-2 px-2 py-6 text-xs text-muted-foreground">
                <Spinner /> Reading marketplace manifest…
              </div>
            )}
            {error && (
              <div className="flex items-start gap-2 rounded border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive">
                <AlertCircle className="size-3.5 shrink-0" />
                <pre className="whitespace-pre-wrap font-mono">{error}</pre>
              </div>
            )}

            {!loading && !error && plugins && (
              <div className="max-h-[420px] space-y-1.5 overflow-y-auto rounded border border-border p-1">
                {plugins.length === 0 ? (
                  <p className="py-10 text-center text-xs text-muted-foreground">
                    This marketplace has no plugins.
                  </p>
                ) : (
                  plugins.map((p, i) => (
                    <PluginRow
                      key={p.name || i}
                      plugin={p}
                      stored={stored}
                      probed={probed}
                      onConfigure={onConfigureConnector}
                    />
                  ))
                )}
              </div>
            )}

            <div className="flex items-center justify-between">
              <Button
                type="button"
                size="sm"
                variant="ghost"
                className="text-destructive hover:text-destructive"
                onClick={handleDelete}
              >
                <Trash2 className="size-3.5" /> Remove source
              </Button>
              <Button
                type="button"
                size="sm"
                variant="outline"
                onClick={handleSync}
                disabled={syncing || source.sync_status === 'syncing'}
              >
                {syncing ? <><Spinner /> Syncing…</> : <><RefreshCw className="size-3.5" /> Sync</>}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

function PluginRow({
  plugin: p, stored, probed, onConfigure,
}: {
  plugin: MarketplaceSourcePlugin
  stored: ConnectorValue[]
  probed: Map<string, string>
  onConfigure?: (focus: string) => void
}) {
  const skills = entryNames(p.skills)
  const commands = entryNames(p.commands)
  const agents = entryNames(p.agents)
  const storedNames = useMemo(() => new Set(stored.map((v) => v.name)), [stored])
  const groups = useMemo(() => pluginRequirementGroups(p), [p])
  // A requirement counts as set when the Connectors store holds it OR the
  // runtime's env probe says a spawned agent would see it anyway (claude
  // settings.json env block / daemon process env).
  const isSet = (name: string, aliases?: string[]) =>
    [name, ...(aliases ?? [])].some((n) => storedNames.has(n) || probed.has(n))
  // Provenance label for a satisfied entry, for entries not in the store.
  const setVia = (name: string, aliases?: string[]): string | undefined => {
    for (const n of [name, ...(aliases ?? [])]) {
      if (storedNames.has(n)) return undefined // store is the default, no label
      const src = probed.get(n)
      if (src === 'claude-settings') return 'settings.json'
      if (src === 'process-env') return 'host env'
      if (src !== undefined) return undefined
    }
    return undefined
  }
  const missing = groups.reduce((n, g) => n + g.entries.filter(
    (e) => !e.optional && !isSet(e.name, e.aliases),
  ).length, 0)
  return (
    <div className="rounded-md bg-card px-2.5 py-2 hover:bg-accent/40">
      <div className="flex items-center gap-2 flex-wrap">
        <Package className="size-3.5 shrink-0 text-info" />
        <span className="truncate text-sm font-medium">{p.name}</span>
        {p.version && <span className="text-[10px] text-muted-foreground">v{p.version}</span>}
        {groups.length > 0 && (
          <span
            className={`ml-auto inline-flex items-center gap-1 text-[10px] ${missing > 0 ? 'text-warning' : 'text-success'}`}
            title={missing > 0 ? `${missing} required credential(s) not configured` : 'All required credentials configured'}
          >
            <KeyRound className="size-2.5" />
            {missing > 0 ? `${missing} missing` : 'ready'}
          </span>
        )}
      </div>
      {p.description && (
        <p className="mt-0.5 line-clamp-2 text-[11px] text-muted-foreground">{p.description}</p>
      )}
      {(skills.length > 0 || commands.length > 0 || agents.length > 0) && (
        <div className="mt-1.5 flex flex-wrap gap-1">
          {skills.map((s) => (
            <CapabilityChip key={`s-${s}`} icon={<Sparkles className="size-2.5" />} label={s} kind="skill" />
          ))}
          {commands.map((c) => (
            <CapabilityChip key={`c-${c}`} icon={<Terminal className="size-2.5" />} label={`/${c}`} kind="command" />
          ))}
          {agents.map((a) => (
            <CapabilityChip key={`a-${a}`} icon={<Bot className="size-2.5" />} label={a} kind="agent" />
          ))}
        </div>
      )}
      {groups.length > 0 && (
        <div className="mt-2 flex flex-col gap-1 border-t border-border/60 pt-2">
          <p className="text-[10px] font-medium uppercase tracking-wider text-muted-foreground/70">
            Requirements
          </p>
          {groups.map((g) => {
            // Tri-state, same vocabulary as the Connectors page: a required
            // field with no value is "missing"; every field holding a value
            // is "set"; an optional field nobody set is "not set" — never
            // presented as configured just because nothing blocks the run.
            const groupMissing = g.entries.some((e) => !e.optional && !isSet(e.name, e.aliases))
            const groupSet = g.entries.length > 0 && g.entries.every((e) => isSet(e.name, e.aliases))
            return (
              <div key={g.key} className="flex items-center gap-2 py-0.5 text-xs">
                {groupMissing ? (
                  <CircleAlert className="size-3.5 shrink-0 text-warning" />
                ) : groupSet ? (
                  <CheckCircle2 className="size-3.5 shrink-0 text-success" />
                ) : (
                  <CircleDashed className="size-3.5 shrink-0 text-muted-foreground" />
                )}
                <span className={g.service ? '' : 'font-mono'}>{g.label}</span>
                {g.detected && (
                  <span className="rounded bg-muted px-1 text-[10px] text-muted-foreground" title="Referenced in the plugin's .mcp.json but not declared in its manifest">
                    detected
                  </span>
                )}
                {groupSet ? (
                  <span className="ml-auto shrink-0 text-[11px] text-muted-foreground">
                    {(() => {
                      const via = g.entries.map((e) => setVia(e.name, e.aliases)).find(Boolean)
                      return via ? `set · ${via}` : 'set'
                    })()}
                  </span>
                ) : (
                  <button
                    type="button"
                    className="ml-auto inline-flex shrink-0 items-center gap-0.5 text-[11px] text-info hover:underline"
                    onClick={() => {
                      // Deep-link to the first unfilled variable of the group
                      // (the Connectors page focuses by env var name).
                      const target = g.entries.find((e) => !isSet(e.name, e.aliases)) ?? g.entries[0]
                      onConfigure?.(target?.name ?? g.key)
                    }}
                  >
                    {!groupMissing && <span className="text-muted-foreground">not set ·&nbsp;</span>}
                    Configure <ArrowRight className="size-3" />
                  </button>
                )}
              </div>
            )
          })}
          {(p.requires?.bins?.length ?? 0) > 0 && (
            <p className="text-[11px] text-muted-foreground">
              CLI tools on the daemon host:{' '}
              {p.requires!.bins!.map((b) => b.name + (b.installHint ? ` (${b.installHint})` : '')).join(', ')}
            </p>
          )}
        </div>
      )}
    </div>
  )
}

// A requirement group is what one status line represents: a catalog service
// ("Jira" — possibly several env fields) or one raw env name the catalog
// doesn't know. key doubles as the Connectors deep-link focus.
interface ReqGroup {
  key: string
  label: string
  service?: ConnectorService
  detected?: boolean
  entries: { name: string; optional: boolean; aliases?: string[] }[]
}

// pluginRequirementGroups folds a marketplace plugin's enriched dependency
// data (requires + detectedEnv) into display groups, mapping env names onto
// catalog services wherever possible.
function pluginRequirementGroups(p: MarketplaceSourcePlugin): ReqGroup[] {
  const groups = new Map<string, ReqGroup>()
  const add = (name: string, optional: boolean, declared: boolean) => {
    const svc = serviceForEnvName(name)
    if (svc) {
      const field = fieldForEnvName(svc, name)
      const g = groups.get(svc.id) ?? { key: svc.id, label: svc.label, service: svc, entries: [] }
      if (!g.entries.some((e) => e.name === (field?.name ?? name))) {
        g.entries.push({
          name: field?.name ?? name,
          optional: optional || !!field?.optional,
          aliases: field?.aliases,
        })
      }
      groups.set(svc.id, g)
      return
    }
    if (!groups.has(name)) {
      groups.set(name, { key: name, label: name, detected: !declared, entries: [{ name, optional }] })
    }
  }
  // Explicit `services` declarations surface the service even before any env
  // name matches (the catalog knows its fields).
  for (const id of p.requires?.services ?? []) {
    const svc = serviceByID(id)
    if (svc && !groups.has(svc.id)) {
      groups.set(svc.id, {
        key: svc.id,
        label: svc.label,
        service: svc,
        entries: svc.fields.map((f) => ({ name: f.name, optional: !!f.optional, aliases: f.aliases })),
      })
    }
  }
  for (const r of p.requires?.env ?? []) {
    if (r.name) add(r.name, !!r.optional, true)
  }
  for (const name of p.detectedEnv ?? []) {
    if ((p.requires?.env ?? []).some((r) => r.name === name || r.aliases?.includes(name))) continue
    add(name, true, false)
  }
  return Array.from(groups.values())
}

function CapabilityChip({ icon, label, kind }: { icon: React.ReactNode; label: string; kind: string }) {
  return (
    <span
      title={kind}
      className="inline-flex items-center gap-1 rounded border border-border bg-muted/50 px-1.5 py-0.5 text-[10px] text-muted-foreground"
    >
      {icon}
      {label}
    </span>
  )
}

// entryNames normalizes a marketplace.json capability list into display
// names. Entries come in two shapes: relative paths ("./skills/iam-tool" →
// "iam-tool") or objects with a name field.
function entryNames(v: unknown): string[] {
  if (!Array.isArray(v)) return []
  const out: string[] = []
  for (const e of v) {
    if (typeof e === 'string') {
      const parts = e.replace(/\/+$/, '').split('/')
      const base = parts[parts.length - 1]
      if (base && base !== '.') out.push(base)
    } else if (e && typeof e === 'object' && typeof (e as { name?: unknown }).name === 'string') {
      out.push((e as { name: string }).name)
    }
  }
  return out
}

function SyncBadge({ status, error }: { status: string; error?: string }) {
  switch (status) {
    case 'synced':
      return (
        <span className="flex items-center gap-0.5 text-success">
          <CheckCircle2 className="size-3" /> synced
        </span>
      )
    case 'syncing':
      return (
        <span className="flex items-center gap-0.5 text-info">
          <Loader2 className="size-3 animate-spin" /> syncing
        </span>
      )
    case 'error':
      return (
        <span className="flex items-center gap-0.5 text-destructive" title={error}>
          <AlertCircle className="size-3" /> error
        </span>
      )
    default:
      return <span className="text-muted-foreground">pending</span>
  }
}
