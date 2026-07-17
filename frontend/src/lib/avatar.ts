// Deterministic soft-palette avatar from an opaque key. Produces a
// muted pastel background + darker foreground color pair, drawn from
// the same hue family. The result blends with warm neutral UIs instead
// of looking like randomly-placed Material defaults.

export function initials(name: string): string {
  const cleaned = name.trim().replace(/[^A-Za-z0-9]/g, '')
  if (!cleaned) return '??'
  return cleaned.slice(0, 2).toUpperCase()
}

function hash32(s: string): number {
  let h = 0x811c9dc5
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i)
    h = Math.imul(h, 0x01000193) >>> 0
  }
  return h
}

/** Returns { bg, fg } CSS color strings for a soft-label avatar. */
export function colorsForKey(key: string): { bg: string; fg: string } {
  const h = hash32(key)
  const hue = h % 360
  const sat = 30 + ((h >>> 8) % 15) // 30-44% — muted
  return {
    bg: `hsl(${hue} ${sat}% 90%)`,   // very light pastel
    fg: `hsl(${hue} ${sat + 10}% 35%)`, // darker same-family
  }
}

// Legacy — kept for any code that still uses gradient backgrounds
export function gradientForKey(key: string): string {
  const { bg } = colorsForKey(key)
  return bg
}
