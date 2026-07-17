import { useState } from 'react'
import { ArrowUpCircle, Check, Copy } from 'lucide-react'
import type { RuntimeState } from '../hooks/useDashboardWS'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'

// DaemonUpdateDialog pops up when any connected runtime is running a daemon
// older than the version this server serves. The server flags the mismatch
// (RuntimeState.update_available) and hands us a same-origin install one-liner
// (install_command) that reinstalls the daemon in place.
//
// It is intentionally not permanently dismissable: closing (Later / Esc /
// backdrop) only hides it for the current session, so it returns on the next
// load until the daemon is actually updated. (No localStorage — we don't want
// a stale daemon to go silently un-prompted across reloads.)
export function DaemonUpdateDialog({ runtimes }: { runtimes: Map<string, RuntimeState> }) {
  const [hidden, setHidden] = useState(false)
  const [copied, setCopied] = useState(false)

  const stale = [...runtimes.values()].filter((r) => r.update_available)
  const latest = stale.find((r) => r.latest_version)?.latest_version ?? ''
  const cmd = stale.find((r) => r.install_command)?.install_command ?? ''

  const open = stale.length > 0 && !hidden
  const names = stale.map((r) => r.name).join(', ')
  const plural = stale.length > 1

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(cmd)
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    } catch {
      /* clipboard blocked (insecure context / permissions) — user can select manually */
    }
  }

  return (
    <Dialog open={open} onOpenChange={(o) => !o && setHidden(true)}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <ArrowUpCircle className="size-4 text-brand" />
            Daemon update required{latest && ` (${latest})`}
          </DialogTitle>
          <DialogDescription>
            {names} {plural ? 'are' : 'is'} running an older daemon. Run this on{' '}
            {plural ? 'each machine' : 'that machine'} to update:
          </DialogDescription>
        </DialogHeader>

        {cmd && (
          <code className="block select-all rounded-md bg-muted px-3 py-2 font-mono text-xs break-all text-foreground">
            {cmd}
          </code>
        )}

        <DialogFooter>
          <Button variant="outline" onClick={() => setHidden(true)}>
            Later
          </Button>
          {cmd && (
            <Button onClick={copy}>
              {copied ? <Check className="size-4" /> : <Copy className="size-4" />}
              {copied ? 'Copied' : 'Copy command'}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
