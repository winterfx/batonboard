// relative renders a short relative timestamp from an ISO8601 string.
//   < 60s   "just now"
//   < 60m   "5m ago"
//   < 24h   "2h ago"
//   < 30d   "3d ago"
//   else    "12mo ago" or "2y ago"
export function relative(iso: string | undefined | null): string {
  if (!iso) return ''
  const t = Date.parse(normalizeTs(iso))
  if (Number.isNaN(t)) return ''
  const sec = Math.max(0, Math.round((Date.now() - t) / 1000))
  if (sec < 30) return 'just now'
  if (sec < 60) return `${sec}s ago`
  const min = Math.round(sec / 60)
  if (min < 60) return `${min}m ago`
  const hr = Math.round(min / 60)
  if (hr < 24) return `${hr}h ago`
  const d = Math.round(hr / 24)
  if (d < 30) return `${d}d ago`
  const mo = Math.round(d / 30)
  if (mo < 12) return `${mo}mo ago`
  const y = Math.round(mo / 12)
  return `${y}y ago`
}

// SQLite's datetime('now') returns "YYYY-MM-DD HH:MM:SS" — UTC, but no 'Z' and
// using a space separator. Browsers parse that as local time, which puts every
// timestamp off by the local UTC offset. Normalize to RFC 3339 UTC.
function normalizeTs(s: string): string {
  if (/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(\.\d+)?$/.test(s)) {
    return s.replace(' ', 'T') + 'Z'
  }
  return s
}
