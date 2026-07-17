import { useEffect, useState } from 'react'
import { api, AuthError, type Me } from './api/client'
import { stripBase } from './lib/base'
import { installExternalLinkOpener } from './lib/externalLinks'
import { LoginPage } from './pages/Login'
import { DashboardPage } from './pages/Dashboard'
import { PairDaemonPage } from './pages/PairDaemon'

type AuthState =
  | { kind: 'loading' }
  | { kind: 'anon' }
  | { kind: 'authed'; me: Me }

function readRoute() {
  const path = stripBase(window.location.pathname)
  const params = new URLSearchParams(window.location.search)
  if (path.startsWith('/pair')) {
    const code = params.get('code') || ''
    return { name: 'pair' as const, code }
  }
  return { name: 'dashboard' as const }
}

export function App() {
  const [state, setState] = useState<AuthState>({ kind: 'loading' })
  const route = readRoute()

  useEffect(() => {
    let cancelled = false
    api.me()
      .then((me) => { if (!cancelled) setState({ kind: 'authed', me }) })
      .catch((err) => {
        if (cancelled) return
        if (err instanceof AuthError) setState({ kind: 'anon' })
        else setState({ kind: 'anon' })
      })
    return () => { cancelled = true }
  }, [])

  // Desktop (Wails) build: reroute external-link clicks through the OS —
  // WKWebView drops target="_blank" and vscode:// navigations silently.
  useEffect(() => {
    if (state.kind !== 'authed' || !state.me.native_links) return
    return installExternalLinkOpener()
  }, [state])

  if (state.kind === 'loading') {
    return (
      <div className="flex h-svh items-center justify-center bg-background">
        <p className="text-sm text-muted-foreground">loading…</p>
      </div>
    )
  }

  // Any unauthenticated route (including /pair) shows the email+password login.
  // LoginPage captures the current URL and returns the user there after sign-in,
  // so the approve handler still knows who is approving.
  if (state.kind === 'anon') {
    return <LoginPage />
  }

  if (route.name === 'pair') {
    if (!route.code) {
      return (
        <div className="flex h-svh items-center justify-center bg-background">
          <div className="rounded-xl border border-border bg-card p-6">
            <h1 className="text-lg font-semibold">Missing code</h1>
            <p className="mt-2 text-sm text-muted-foreground">No pairing code in URL.</p>
          </div>
        </div>
      )
    }
    return <PairDaemonPage code={route.code} />
  }

  return <DashboardPage me={state.me} onLogout={async () => {
    await api.logout()
    setState({ kind: 'anon' })
  }} />
}
