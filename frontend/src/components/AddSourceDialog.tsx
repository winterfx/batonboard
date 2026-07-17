import { useState } from 'react'
import { toast } from 'sonner'
import { api } from '../api/client'
import {
  Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'

interface Props {
  isOpen: boolean
  onClose: () => void
  onCreated: () => void
}

export function AddSourceDialog({ isOpen, onClose, onCreated }: Props) {
  const [gitUrl, setGitUrl] = useState('')
  const [saving, setSaving] = useState(false)

  const reset = () => {
    setGitUrl('')
  }

  const handleSubmit = async () => {
    if (!gitUrl.trim()) return
    setSaving(true)
    try {
      await api.createMarketplaceSource({
        type: 'plugin',
        git_url: gitUrl.trim(),
      })
      toast.success('Source added')
      reset()
      onCreated()
      onClose()
    } catch (err) {
      toast.error((err as Error)?.message || 'Failed to add source')
    } finally {
      setSaving(false)
    }
  }

  return (
    <Dialog open={isOpen} onOpenChange={(o) => { if (!o) { reset(); onClose() } }}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Add Marketplace Source</DialogTitle>
        </DialogHeader>

        <div className="space-y-4">
          <div>
            <label className="mb-1 block text-sm font-medium">Git URL</label>
            <Input
              placeholder="https://github.com/org/plugins-registry.git"
              value={gitUrl}
              onChange={(e) => setGitUrl(e.target.value)}
            />
            <p className="mt-1 text-xs text-muted-foreground">
              Repo must contain .claude-plugin/marketplace.json (or .claude-plugin/plugin.json).
              The name comes from the marketplace itself.
            </p>
          </div>
        </div>

        <DialogFooter>
          <Button variant="ghost" onClick={() => { reset(); onClose() }}>
            Cancel
          </Button>
          <Button onClick={handleSubmit} disabled={saving || !gitUrl.trim()}>
            {saving ? 'Adding…' : 'Add Source'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
