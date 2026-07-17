// The URL path prefix the app is served under, derived from vite's build-time
// `base` (set via VITE_BASE_PATH, e.g. "/kanban"). import.meta.env.BASE_URL is
// always present and ends with "/" ("/" at root, "/kanban/" under a prefix);
// we keep a no-trailing-slash form for easy concatenation.
//
// Used everywhere a path leaves the SPA's control: API fetches, the dashboard
// WebSocket URL, route matching, and the daemon `--server` hint. At root,
// BASE_PATH is "" so everything behaves exactly as before.
export const BASE_PATH = import.meta.env.BASE_URL.replace(/\/$/, '')

// withBase prefixes an absolute app path (e.g. "/api/me") with BASE_PATH.
export function withBase(path: string): string {
  return BASE_PATH + (path.startsWith('/') ? path : '/' + path)
}

// stripBase removes BASE_PATH from a pathname for client-side route matching.
export function stripBase(pathname: string): string {
  if (BASE_PATH && pathname.startsWith(BASE_PATH)) {
    return pathname.slice(BASE_PATH.length) || '/'
  }
  return pathname
}
