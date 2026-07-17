// Deep links into the user's local editor via the vscode:// URL scheme.
//
// These links only work when the daemon runs on the same machine as the
// browser (the default setup) — vscode://file/ opens a path on the
// machine the browser is on. The scheme is fixed to `vscode://file` on
// purpose: transcript text is model output, so we never pass it through
// to an arbitrary URI — we only build file-open links from paths we
// extracted and normalized ourselves.

/** vscodeFileURL builds a link that opens an absolute path (file or
 *  folder) in local VS Code, optionally jumping to a line. */
export function vscodeFileURL(absPath: string, line?: number): string {
  return `vscode://file${absPath}${line ? `:${line}` : ''}`
}

/** taskWorkspacePath mirrors backend-go/internal/taskspace.ComputePath:
 *  each task runs in <parent-of-agent-dir>/.<agent-dir-base>.tasks/<taskID>.
 *  The shape is part of the daemon/server contract, so the frontend can
 *  derive it without a round-trip. */
export function taskWorkspacePath(agentDir: string, taskID: string): string {
  const clean = normalize(agentDir)
  const i = clean.lastIndexOf('/')
  const parent = i > 0 ? clean.slice(0, i) : ''
  const base = clean.slice(i + 1)
  return `${parent}/.${base}.tasks/${taskID}`
}

/** normalize collapses `.`, `..` and duplicate slashes in an absolute
 *  POSIX path. Returns '' when `..` would climb above the root. */
function normalize(p: string): string {
  const out: string[] = []
  for (const seg of p.split('/')) {
    if (!seg || seg === '.') continue
    if (seg === '..') {
      if (out.length === 0) return ''
      out.pop()
    } else {
      out.push(seg)
    }
  }
  return '/' + out.join('/')
}

/** resolveTranscriptPath turns a path found in transcript text into an
 *  absolute path safe to deep-link, or null to leave the text alone.
 *  Relative paths resolve against the session workdir and must stay
 *  inside it (transcripts are model output — don't let `../` walk to
 *  arbitrary link targets). Absolute paths pass through normalized. */
export function resolveTranscriptPath(workdir: string, raw: string): string | null {
  if (raw.startsWith('/')) {
    const abs = normalize(raw)
    return abs.length > 1 ? abs : null
  }
  if (!workdir.startsWith('/')) return null
  const abs = normalize(`${workdir}/${raw}`)
  const root = normalize(workdir)
  return abs.startsWith(root + '/') ? abs : null
}

export interface PathToken {
  kind: 'path'
  /** Text as it appeared, including any :line suffix (display string). */
  raw: string
  /** Resolved absolute path on the daemon host. */
  abs: string
  line?: number
}

export type LinkifyToken = string | PathToken

// A linkable candidate: optional /, ./ or ../ prefix, ≥2 slash-separated
// segments, last segment with a short extension, optional :line suffix.
// Requiring the extension keeps prose like "and/or" or "input/output"
// from turning into links.
const CANDIDATE =
  /(^|[\s(（["'`,;，；])((?:\.{1,2}\/|\/)?[\w.@+-]+(?:\/[\w.@+-]+)+\.[A-Za-z0-9]{1,8})(:\d+)?/g

// First segment that looks like a bare hostname (github.com/...) — those
// are URLs, not files. Scheme-prefixed URLs never reach this code: the
// boundary group rejects matches preceded by "//".
const HOSTNAME = /^[A-Za-z0-9-]+(\.[A-Za-z]{2,})+$/

/** linkifyPaths splits text into plain strings and PathTokens for every
 *  candidate that resolves under the session workdir. */
export function linkifyPaths(text: string, workdir: string): LinkifyToken[] {
  const out: LinkifyToken[] = []
  let last = 0
  CANDIDATE.lastIndex = 0
  for (let m = CANDIDATE.exec(text); m; m = CANDIDATE.exec(text)) {
    const [, boundary, path, lineSuffix] = m
    const start = m.index + boundary.length
    const firstSeg = path.slice(0, path.indexOf('/'))
    if (HOSTNAME.test(firstSeg)) continue
    const abs = resolveTranscriptPath(workdir, path)
    if (!abs) continue
    if (start > last) out.push(text.slice(last, start))
    out.push({
      kind: 'path',
      raw: path + (lineSuffix ?? ''),
      abs,
      line: lineSuffix ? parseInt(lineSuffix.slice(1), 10) : undefined,
    })
    last = start + path.length + (lineSuffix?.length ?? 0)
  }
  if (out.length === 0) return [text]
  if (last < text.length) out.push(text.slice(last))
  return out
}
