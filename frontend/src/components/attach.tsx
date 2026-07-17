import { Paperclip, X } from 'lucide-react'
import { toast } from 'sonner'
import { useKeyedTransient } from '../lib/drafts'

// Client-side attachment guards; the server enforces the same limits.
export const MAX_ATTACH_FILES = 4
export const MAX_ATTACH_SIZE = 5 << 20

export function fmtSize(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)}MB`
  if (n >= 1024) return `${Math.round(n / 1024)}KB`
  return `${n}B`
}

/** Attachment names recorded in a user message's meta (object from live
 *  frames, JSON string from persisted rows). */
export function attachmentsOf(meta: unknown): { name: string; size?: number }[] {
  let m = meta
  if (typeof m === 'string' && m) {
    try { m = JSON.parse(m) } catch { return [] }
  }
  if (!m || typeof m !== 'object') return []
  const arr = (m as { attachments?: unknown }).attachments
  if (!Array.isArray(arr)) return []
  return arr.filter((a): a is { name: string; size?: number } =>
    !!a && typeof a === 'object' && typeof (a as { name?: unknown }).name === 'string')
}

// Staged files per surface, module-level for the same reason as composer
// drafts (lib/drafts.ts): picked-but-unsent files survive the composer
// unmounting on view switches. File handles stay readable after unmount, so
// the deferred upload on the next send works unchanged.
const staged = new Map<string, File[]>()
const emptyFiles = () => [] as File[]
const filesAreEmpty = (v: File[]) => v.length === 0

/** Staged-file state + the pick/paste/drop handlers every composer shares.
 *  Files wait client-side until the next send uploads them into the owner's
 *  server-side attachment queue. `key` names the surface ("task:<id>" /
 *  "conv:<id>") so each one keeps its own staged set. */
export function useAttachments(key: string, disabled?: boolean) {
  const [pendingFiles, setPendingFiles] = useKeyedTransient(staged, key, emptyFiles, filesAreEmpty)

  const addFiles = (list: FileList | File[] | null | undefined) => {
    if (!list || disabled) return
    const incoming = Array.from(list)
    setPendingFiles((prev) => {
      const next = [...prev]
      for (const f of incoming) {
        if (next.length >= MAX_ATTACH_FILES) {
          toast.warning(`Max ${MAX_ATTACH_FILES} files per message`)
          break
        }
        if (f.size > MAX_ATTACH_SIZE) {
          toast.warning(`${f.name} exceeds ${fmtSize(MAX_ATTACH_SIZE)}`)
          continue
        }
        next.push(f)
      }
      return next
    })
  }
  const removeFile = (idx: number) =>
    setPendingFiles((prev) => prev.filter((_, i) => i !== idx))
  const onPasteFiles = (e: React.ClipboardEvent) => {
    const files = Array.from(e.clipboardData?.files ?? [])
    if (files.length > 0) {
      e.preventDefault()
      addFiles(files)
    }
  }
  const onDropFiles = (e: React.DragEvent) => {
    e.preventDefault()
    addFiles(e.dataTransfer?.files)
  }

  return { pendingFiles, setPendingFiles, addFiles, removeFile, onPasteFiles, onDropFiles }
}

// AttachChips lists files staged for the next send, each removable.
export function AttachChips({ files, onRemove }: { files: File[]; onRemove: (i: number) => void }) {
  if (files.length === 0) return null
  return (
    <div className="mb-2 flex flex-wrap gap-1.5">
      {files.map((f, i) => (
        <span key={`${f.name}-${i}`} className="inline-flex max-w-56 items-center gap-1 rounded border border-border bg-muted/60 px-1.5 py-0.5 text-xs">
          <Paperclip className="size-3 shrink-0 text-muted-foreground" />
          <span className="truncate">{f.name}</span>
          <span className="shrink-0 text-muted-foreground">{fmtSize(f.size)}</span>
          <button
            type="button"
            onClick={() => onRemove(i)}
            aria-label={`Remove ${f.name}`}
            className="shrink-0 rounded text-muted-foreground hover:text-foreground"
          >
            <X className="size-3" />
          </button>
        </span>
      ))}
    </div>
  )
}
