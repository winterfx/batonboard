import { useState } from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { api, ApiError, AuthError } from '../api/client'

type Mode = 'login' | 'register'

export function LoginPage() {
  const next = (window.location.pathname + window.location.search) || '/'
  const params = new URLSearchParams(window.location.search)
  const [mode, setMode] = useState<Mode>('login')
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [name, setName] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState<string | null>(params.get('error'))

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    const addr = email.trim()
    if (!addr || !addr.includes('@')) {
      setError('Enter a valid email address.')
      return
    }
    if (mode === 'register' && password.length < 8) {
      setError('Password must be at least 8 characters.')
      return
    }
    if (!password) {
      setError('Enter your password.')
      return
    }
    setSubmitting(true)
    setError(null)
    try {
      if (mode === 'register') {
        await api.register(addr, password, name.trim() || undefined)
      } else {
        await api.login(addr, password)
      }
      // Full reload so App re-runs /api/me and lands authenticated.
      window.location.assign(next)
    } catch (err) {
      setError(friendlyError(err, mode))
      setSubmitting(false)
    }
  }

  return (
    <div className="flex h-svh items-center justify-center bg-background px-4">
      <div className="w-full max-w-sm rounded-xl border border-border bg-card p-8 shadow-xl">
        <div className="mb-6 flex items-center gap-3">
          <img
            src={`${import.meta.env.BASE_URL}robot.png`}
            alt=""
            aria-hidden
            className="h-9 w-9 rounded-md object-cover"
          />
          <div>
            <h1 className="font-serif text-xl font-semibold">batonboard</h1>
            <p className="text-xs text-muted-foreground">agent operations console</p>
          </div>
        </div>

        <p className="mb-4 text-sm text-muted-foreground">
          {mode === 'login'
            ? 'Sign in with your email and password.'
            : 'Create an account with your email and a password.'}
        </p>

        {error && (
          <p className="mb-3 rounded border border-destructive/30 bg-destructive/10 px-3 py-2 text-sm text-destructive">
            {error}
          </p>
        )}

        <form onSubmit={submit} className="space-y-3">
          <Input
            type="email"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            placeholder="you@example.com"
            autoFocus
            autoComplete="email"
          />
          <Input
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            placeholder="Password"
            autoComplete={mode === 'register' ? 'new-password' : 'current-password'}
          />
          {mode === 'register' && (
            <Input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="Display name (optional)"
              autoComplete="name"
            />
          )}
          <Button type="submit" className="w-full" disabled={submitting}>
            {submitting
              ? mode === 'register'
                ? 'Creating account…'
                : 'Signing in…'
              : mode === 'register'
                ? 'Create account'
                : 'Sign in'}
          </Button>
        </form>

        <p className="mt-6 text-center text-xs text-muted-foreground">
          {mode === 'login' ? "Don't have an account? " : 'Already have an account? '}
          <button
            type="button"
            className="font-medium text-foreground underline-offset-2 hover:underline"
            onClick={() => {
              setMode(mode === 'login' ? 'register' : 'login')
              setError(null)
            }}
          >
            {mode === 'login' ? 'Create one' : 'Sign in'}
          </button>
        </p>
      </div>
    </div>
  )
}

// friendlyError maps the backend error codes to readable copy. A failed
// password login comes back as 401 → AuthError; everything else is an
// ApiError carrying the backend's `error` code.
function friendlyError(err: unknown, mode: Mode): string {
  if (err instanceof AuthError) {
    return mode === 'login' ? 'Incorrect email or password.' : 'Authentication failed.'
  }
  const code = err instanceof ApiError ? err.code : (err as Error)?.message
  switch (code) {
    case 'email_taken':
      return 'That email is already registered. Try signing in instead.'
    case 'invalid_credentials':
      return 'Incorrect email or password.'
    case 'weak_password':
      return 'Password must be at least 8 characters.'
    case 'invalid_email':
      return 'Enter a valid email address.'
    default:
      return code || (mode === 'register' ? 'Could not create account.' : 'Sign in failed.')
  }
}
