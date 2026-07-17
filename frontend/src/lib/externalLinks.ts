// In the Wails desktop build the SPA runs inside a WKWebView pointed at the
// loopback server. WKWebView silently drops target="_blank" clicks (they
// request a new window nothing implements) and cancels custom-scheme
// navigations like vscode://, so every external link in the app is dead.
// When /api/me reports native_links, this document-level interceptor
// reroutes those clicks through POST /api/native/open-url, which hands the
// URL to the OS (default browser / VS Code). Browser deployments never
// install it — normal anchor behavior stays untouched.

import { api } from '../api/client'

export function installExternalLinkOpener(): () => void {
  const onClick = (e: MouseEvent) => {
    // Respect clicks something else already handled (e.g. Markdown's
    // onOpenPath) and modified clicks asking for tab/window semantics.
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    const a = (e.target as HTMLElement | null)?.closest?.('a[href]') as HTMLAnchorElement | null
    if (!a) return
    const href = a.href // resolved absolute URL
    const external = href.startsWith('vscode:')
      || ((href.startsWith('http:') || href.startsWith('https:')) && a.target === '_blank')
    if (!external) return
    e.preventDefault()
    api.openURL(href).catch(() => {
      // Server refused or errored — fall back to the default path so the
      // click is never a silent no-op outside the desktop shell.
      window.open(href, '_blank', 'noopener')
    })
  }
  document.addEventListener('click', onClick)
  return () => document.removeEventListener('click', onClick)
}
