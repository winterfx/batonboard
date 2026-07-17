import { useEffect, useMemo, useState } from 'react'
import { Package, Check, AlertCircle, Plus } from 'lucide-react'
import { api, type MarketplaceSource } from '../api/client'
import { AddSourceDialog } from './AddSourceDialog'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Spinner } from '@/components/ui/spinner'
import { cn } from '../lib/utils'

export interface CatalogEntry {
  pluginId: string // "<plugin-name>@<marketplace-name>" — what claude installs
  name: string
  description?: string
  sourceName: string
}

interface Props {
  isOpen: boolean
  onClose: () => void
  selected: string[]
  onChange: (ids: string[]) => void
}

// PluginBrowseDialog mirrors the old InstallPluginDialog: a searchable, source-
// filtered marketplace browser. The difference forced by decoupling is that it
// reads the user's synced marketplace sources (no runtime) and each row Adds
// the plugin to the agent's declared capabilities (installed at task dispatch)
// rather than installing it onto a runtime now.
export function PluginBrowseDialog({ isOpen, onClose, selected, onChange }: Props) {
  const [catalog, setCatalog] = useState<CatalogEntry[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [query, setQuery] = useState('')
  const [marketFilter, setMarketFilter] = useState('all')
  const [showAddSource, setShowAddSource] = useState(false)

  const load = async () => {
    setLoading(true)
    setError(null)
    try {
      const sources = await api.listMarketplaceSources()
      const synced = sources.filter((s: MarketplaceSource) => s.sync_status === 'synced')
      const lists = await Promise.all(
        synced.map(async (s) => {
          try {
            const plugins = await api.listSourcePlugins(s.id)
            return plugins.map((p) => ({
              pluginId: `${p.name}@${s.name}`,
              name: p.name,
              description: p.description,
              sourceName: s.name,
            }))
          } catch {
            return []
          }
        }),
      )
      setCatalog(lists.flat())
    } catch (err) {
      setError((err as Error)?.message || 'list failed')
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    if (isOpen) void load()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isOpen])

  const markets = useMemo(
    () => Array.from(new Set(catalog.map((c) => c.sourceName))).sort(),
    [catalog],
  )

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    return catalog.filter(
      (c) =>
        (marketFilter === 'all' || c.sourceName === marketFilter) &&
        (!q || c.name.toLowerCase().includes(q) || (c.description || '').toLowerCase().includes(q) || c.sourceName.toLowerCase().includes(q)),
    )
  }, [catalog, query, marketFilter])

  const toggle = (id: string) => {
    onChange(selected.includes(id) ? selected.filter((x) => x !== id) : [...selected, id])
  }

  return (
    <>
      <Dialog open={isOpen} onOpenChange={(o) => !o && onClose()}>
        <DialogContent className="sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>Add capabilities</DialogTitle>
          </DialogHeader>

          <div className="space-y-3">
            <div className="flex items-center gap-2">
              <Input
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="Search plugins by name / description…"
                autoFocus
                className="flex-1"
              />
              <Button type="button" variant="outline" size="sm" onClick={() => setShowAddSource(true)} title="Register a new marketplace source">
                <Plus className="size-3.5" /> Add source
              </Button>
            </div>

            {markets.length > 0 && (
              <div className="flex flex-wrap gap-1.5">
                <Chip active={marketFilter === 'all'} onClick={() => setMarketFilter('all')}>All marketplaces</Chip>
                {markets.map((m) => (
                  <Chip key={m} active={marketFilter === m} onClick={() => setMarketFilter(m)}>{m}</Chip>
                ))}
              </div>
            )}

            <div className="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
              <span>{loading ? 'loading…' : `${filtered.length} of ${catalog.length} plugins`}</span>
              <span>{selected.length} selected</span>
            </div>

            {loading && (
              <div className="flex items-center gap-2 px-2 py-6 text-xs text-muted-foreground">
                <Spinner /> Listing marketplace plugins…
              </div>
            )}
            {error && (
              <div className="flex items-start gap-2 rounded border border-destructive/30 bg-destructive/10 px-3 py-2 text-xs text-destructive">
                <AlertCircle className="size-3.5 shrink-0" />
                <pre className="whitespace-pre-wrap font-mono">{error}</pre>
              </div>
            )}

            {!loading && !error && (
              <div className="max-h-[420px] space-y-1.5 overflow-y-auto rounded border border-border p-1">
                {catalog.length === 0 ? (
                  <p className="py-10 text-center text-xs text-muted-foreground">
                    No marketplace plugins yet. Click “Add source” to register a marketplace; its plugins show up here after it syncs.
                  </p>
                ) : filtered.length === 0 ? (
                  <p className="py-10 text-center text-xs text-muted-foreground">No plugins match.</p>
                ) : (
                  filtered.slice(0, 80).map((p) => (
                    <PluginRow key={p.pluginId} plugin={p} added={selected.includes(p.pluginId)} onToggle={() => toggle(p.pluginId)} />
                  ))
                )}
                {filtered.length > 80 && (
                  <p className="py-2 text-center text-[11px] text-muted-foreground">
                    Showing first 80 of {filtered.length} — narrow the search to see the rest.
                  </p>
                )}
              </div>
            )}
          </div>
        </DialogContent>
      </Dialog>

      <AddSourceDialog
        isOpen={showAddSource}
        onClose={() => setShowAddSource(false)}
        onCreated={() => { setShowAddSource(false); void load() }}
      />
    </>
  )
}

function PluginRow({ plugin: p, added, onToggle }: { plugin: CatalogEntry; added: boolean; onToggle: () => void }) {
  return (
    <div className="flex items-start gap-2 rounded-md bg-card px-2.5 py-2 hover:bg-accent/40">
      <Package className="mt-0.5 size-3.5 shrink-0 text-info" />
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="truncate text-sm font-medium">{p.name}</span>
          <span className="text-[10px] text-muted-foreground">from {p.sourceName}</span>
        </div>
        {p.description && (
          <p className="mt-0.5 line-clamp-2 text-[11px] text-muted-foreground">{p.description}</p>
        )}
      </div>
      <div className="shrink-0">
        {added ? (
          <Button type="button" size="xs" variant="ghost" onClick={onToggle} className="text-success hover:text-success">
            <Check className="size-3" /> added
          </Button>
        ) : (
          <Button type="button" size="xs" variant="outline" onClick={onToggle}>Add</Button>
        )}
      </div>
    </div>
  )
}

function Chip({ active, onClick, children }: { active: boolean; onClick: () => void; children: React.ReactNode }) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={cn(
        'inline-flex h-6 items-center rounded-md border px-2 text-[11px] font-medium transition-colors',
        active ? 'border-brand/50 bg-brand/10 text-brand' : 'border-border bg-card text-muted-foreground hover:bg-accent',
      )}
    >
      {children}
    </button>
  )
}
