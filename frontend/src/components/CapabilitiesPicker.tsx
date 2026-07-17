import { useState } from 'react'
import { Puzzle, Plus, X } from 'lucide-react'
import { PluginBrowseDialog } from './PluginBrowseDialog'
import { Button } from '@/components/ui/button'

interface Props {
  selected: string[]
  onChange: (ids: string[]) => void
}

// CapabilitiesPicker is the inline panel shown in the agent editor — mirroring
// the old CapabilitiesPanel: a header with a count and an Install button, and a
// list of the agent's capabilities. Install opens PluginBrowseDialog to browse
// the synced marketplaces and add plugins. Selected plugin IDs are installed
// into the task workspace at dispatch.
export function CapabilitiesPicker({ selected, onChange }: Props) {
  const [showBrowse, setShowBrowse] = useState(false)

  const remove = (id: string) => onChange(selected.filter((x) => x !== id))

  return (
    <div className="rounded-lg border border-border bg-muted/40 p-3">
      <div className="mb-2 flex items-center gap-1.5">
        <Puzzle className="size-3.5 text-muted-foreground" />
        <span className="text-xs font-medium">Capabilities</span>
        <span className="text-xs text-muted-foreground">
          {selected.length > 0 ? `· ${selected.length}` : ''}
        </span>
        <Button
          type="button"
          variant="ghost"
          size="xs"
          onClick={() => setShowBrowse(true)}
          title="Browse marketplaces and add a plugin"
          className="ml-auto"
        >
          <Plus className="size-3" /> Install
        </Button>
      </div>

      {selected.length === 0 ? (
        <p className="rounded border border-border bg-card px-2 py-2 text-xs text-muted-foreground">
          No capabilities yet. Click Install to add plugins from your marketplaces.
        </p>
      ) : (
        <div className="space-y-1">
          {selected.map((id) => {
            const { name, market } = splitPluginID(id)
            return (
              <div key={id} className="flex items-center gap-2 rounded border border-border bg-card px-2 py-1.5">
                <Puzzle className="size-3 shrink-0 text-info" />
                <span className="truncate text-xs font-medium">{name}</span>
                {market && (
                  <span className="shrink-0 rounded bg-muted px-1.5 py-0 text-[10px] text-muted-foreground">from {market}</span>
                )}
                <button
                  type="button"
                  onClick={() => remove(id)}
                  className="ml-auto shrink-0 text-muted-foreground hover:text-destructive"
                  aria-label={`Remove ${name}`}
                >
                  <X className="size-3.5" />
                </button>
              </div>
            )
          })}
        </div>
      )}

      <PluginBrowseDialog
        isOpen={showBrowse}
        onClose={() => setShowBrowse(false)}
        selected={selected}
        onChange={onChange}
      />
    </div>
  )
}

// splitPluginID splits "name@marketplace" into its parts (market empty if no @).
function splitPluginID(id: string): { name: string; market: string } {
  const i = id.lastIndexOf('@')
  if (i > 0) return { name: id.slice(0, i), market: id.slice(i + 1) }
  return { name: id, market: '' }
}
