import { useEffect, useState } from 'react'
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog'
import { api } from '../api/client'

// AboutDialog mirrors the desktop app's About window: robot app icon, name,
// version, and the "Fable 5 Verified" badge over a warm gradient. Opened by
// clicking the sidebar logo.
export function AboutDialog({ isOpen, onClose }: { isOpen: boolean; onClose: () => void }) {
  const [version, setVersion] = useState('')
  useEffect(() => {
    if (!isOpen) return
    let alive = true
    api.version().then((r) => { if (alive) setVersion(r.version) }).catch(() => {})
    return () => { alive = false }
  }, [isOpen])

  const base = import.meta.env.BASE_URL

  return (
    <Dialog open={isOpen} onOpenChange={(o) => { if (!o) onClose() }}>
      <DialogContent
        className="max-w-sm overflow-hidden border-none p-0 select-none"
        style={{ background: 'linear-gradient(180deg, #FFF7EE 0%, #FDEFE2 100%)' }}
      >
        <DialogTitle className="sr-only">About open kanban</DialogTitle>
        <div className="flex flex-col items-center gap-3.5 px-7 py-8 text-center" style={{ color: '#3A2A20' }}>
          <img
            src={`${base}robot.png`}
            alt=""
            className="rounded-3xl"
            style={{ width: 104, height: 104, boxShadow: '0 8px 24px rgba(180,80,30,.28)' }}
          />
          <h1 className="text-xl font-semibold tracking-tight" style={{ margin: 0 }}>open kanban</h1>
          <p className="text-xs" style={{ opacity: 0.62, margin: 0 }}>
            {version ? `Version ${version}` : 'Loading…'} · agent operations console
          </p>
          <img
            src={`${base}fable5-verified-badge.png`}
            alt="Fable 5 Verified"
            className="mt-1.5 w-full max-w-[320px]"
            style={{ filter: 'drop-shadow(0 4px 10px rgba(120,60,20,.18))' }}
          />
          <p className="text-[11.5px]" style={{ opacity: 0.5, marginTop: 2 }}>Built with Claude · Fable 5</p>
        </div>
      </DialogContent>
    </Dialog>
  )
}
