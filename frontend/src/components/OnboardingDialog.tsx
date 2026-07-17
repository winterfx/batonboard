import { useState } from 'react'
import { Check, Copy, Download, TerminalSquare, Bot } from 'lucide-react'
import { toast } from 'sonner'
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from '@/components/ui/dialog'
import { Button, buttonVariants } from '@/components/ui/button'
import { BASE_PATH } from '@/lib/base'
import { cn } from '@/lib/utils'

interface Props {
  isOpen: boolean
  onClose: () => void
}

// CodeBlock renders a copy-to-clipboard shell snippet.
function CodeBlock({ code }: { code: string }) {
  const [copied, setCopied] = useState(false)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(code)
      setCopied(true)
      toast.success('Copied')
      setTimeout(() => setCopied(false), 1500)
    } catch {
      toast.error('Copy failed — select and copy manually')
    }
  }
  return (
    <div className="group relative w-full min-w-0">
      <pre className="w-full min-w-0 overflow-x-auto rounded-md border border-border bg-muted/60 px-3 py-2 pr-10 font-mono text-xs leading-relaxed text-foreground">
        <code>{code}</code>
      </pre>
      {/* Pinned to the top-right with an opaque backing so horizontally
          scrolled command text never shows through under the icon. */}
      <div className="absolute right-1 top-1 rounded-md bg-muted pl-1">
        <button
          type="button"
          onClick={copy}
          aria-label="Copy command"
          className="rounded p-1.5 text-muted-foreground hover:bg-background hover:text-foreground"
        >
          {copied ? <Check className="size-3.5 text-emerald-500" /> : <Copy className="size-3.5" />}
        </button>
      </div>
    </div>
  )
}

function Step({
  n, icon, title, children,
}: { n: number; icon: React.ReactNode; title: string; children: React.ReactNode }) {
  return (
    <div className="flex gap-3">
      <div className="flex flex-col items-center">
        <div className="flex size-7 shrink-0 items-center justify-center rounded-full bg-primary/10 text-xs font-semibold text-primary">
          {n}
        </div>
      </div>
      <div className="min-w-0 flex-1 space-y-2 pb-1">
        <div className="flex items-center gap-2 text-sm font-medium">
          {icon}
          <span>{title}</span>
        </div>
        {children}
      </div>
    </div>
  )
}

// OnboardingDialog guides a user with no runtime through installing and
// pairing the daemon. The --server / install URL are this server's own origin
// (in server deployments the SPA and API share an origin).
export function OnboardingDialog({ isOpen, onClose }: Props) {
  // Include the base path (e.g. /kanban) so the daemon pairs against the
  // same prefix the SPA/API live under.
  const origin = window.location.origin + BASE_PATH
  const installCmd = `curl -fsSL ${origin}/install.sh | bash`
  const runCmd = `batonboard-daemon run --server ${origin}`
  const runCmdBg = `nohup batonboard-daemon run --server ${origin} >~/.batonboard/daemon.log 2>&1 &`

  return (
    <Dialog open={isOpen} onOpenChange={(o) => { if (!o) onClose() }}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Bot className="size-5 text-primary" />
            Connect your first runtime
          </DialogTitle>
          <DialogDescription>
            You don&apos;t have any runtime yet. A <strong>runtime</strong> is a machine running the
            batonboard daemon, where your agents execute tasks. Set one up in two steps:
          </DialogDescription>
        </DialogHeader>

        <div className="min-w-0 space-y-5 py-1">
          <Step n={1} icon={<Download className="size-4 text-muted-foreground" />} title="Install the daemon">
            <p className="text-xs text-muted-foreground">
              Run this on the machine where agents should work (your laptop or a build host):
            </p>
            <CodeBlock code={installCmd} />
            <p className="text-[11px] text-muted-foreground">
              The install script is coming soon. For now, build from source:{' '}
              <code className="rounded bg-muted px-1 py-0.5 font-mono">make install-daemon</code>{' '}
              (installs <code className="font-mono">batonboard-daemon</code> to{' '}
              <code className="font-mono">~/.local/bin</code>).
            </p>
          </Step>

          <Step n={2} icon={<TerminalSquare className="size-4 text-muted-foreground" />} title="Run &amp; pair it">
            <p className="text-xs text-muted-foreground">
              Start the daemon pointed at this server. The first run opens your browser to approve the
              pairing — once approved, the runtime appears here automatically.
            </p>
            <CodeBlock code={runCmd} />
            <p className="text-[11px] text-muted-foreground">
              This stays in the foreground (it holds a live connection). To keep it running after you
              close the terminal, run it in the background instead:
            </p>
            <CodeBlock code={runCmdBg} />
          </Step>
        </div>

        <DialogFooter>
          <a
            href={`${origin}/extension.zip`}
            download
            className={cn(buttonVariants({ variant: 'outline' }), 'sm:mr-auto')}
          >
            <Download className="size-4" />
            Browser extension
          </a>
          <Button variant="outline" onClick={onClose}>I&apos;ll do this later</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
