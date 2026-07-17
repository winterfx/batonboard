import { useEffect, useState } from 'react'
import { api, type PairingPreview } from '../api/client'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

type State =
  | { kind: 'loading' }
  | { kind: 'error'; message: string }
  | { kind: 'ready'; preview: PairingPreview; runtimeName: string }
  | { kind: 'approving' }
  | { kind: 'done'; callbackUrl: string }

export function PairDaemonPage({ code }: { code: string }) {
  const [state, setState] = useState<State>({ kind: 'loading' })

  useEffect(() => {
    let cancelled = false
    api.pairingPreview(code)
      .then((preview) => {
        if (cancelled) return
        setState({ kind: 'ready', preview, runtimeName: preview.hostname || 'my-machine' })
      })
      .catch((err) => {
        if (cancelled) return
        setState({ kind: 'error', message: err?.message || String(err) })
      })
    return () => { cancelled = true }
  }, [code])

  useEffect(() => {
    if (state.kind === 'done') window.location.replace(state.callbackUrl)
  }, [state])

  return (
    <div className="flex h-svh items-center justify-center bg-background px-4">
      <div className="w-full max-w-md rounded-xl border border-border bg-card p-6 shadow-xl">
        <Body state={state} setState={setState} />
      </div>
    </div>
  )
}

function Body({ state, setState }: { state: State; setState: (s: State) => void }) {
  if (state.kind === 'loading') {
    return <p className="text-sm text-muted-foreground">loading code…</p>
  }
  if (state.kind === 'error') {
    return (
      <>
        <h1 className="mb-2 text-lg font-semibold">Pairing failed</h1>
        <p className="mb-3 text-sm text-muted-foreground">{state.message}</p>
        <p className="text-xs text-muted-foreground">
          Re-run <code className="font-mono">batonboard-daemon login</code> on the machine to get a new code.
        </p>
      </>
    )
  }
  if (state.kind === 'done') {
    return <p className="text-sm text-muted-foreground">returning to daemon…</p>
  }

  const p = state.kind === 'ready' ? state.preview : null
  const submit = async () => {
    if (state.kind !== 'ready') return
    const name = state.runtimeName.trim()
    if (!name) return
    setState({ kind: 'approving' })
    try {
      const res = await api.pairingApprove(state.preview.code, name)
      setState({ kind: 'done', callbackUrl: res.callback_url })
    } catch (err) {
      setState({ kind: 'error', message: (err as Error)?.message || 'approve failed' })
    }
  }

  return (
    <>
      <h1 className="mb-2 text-lg font-semibold">Pair this device</h1>
      <p className="mb-4 text-sm text-muted-foreground">
        A daemon on the machine below is requesting access to your account.
      </p>
      {p && (
        <div className="mb-4 rounded-md border border-border bg-muted/40 p-3 font-mono text-xs">
          <div>hostname: <strong>{p.hostname || '(unknown)'}</strong></div>
          <div>os/arch: {p.os || '?'} / {p.arch || '?'}</div>
          <div>code: {p.code}</div>
        </div>
      )}
      <Label className="mb-1.5 text-xs text-muted-foreground">
        Runtime name (how this machine shows up in the dashboard)
      </Label>
      <Input
        value={state.kind === 'ready' ? state.runtimeName : ''}
        disabled={state.kind !== 'ready'}
        onChange={(e) => state.kind === 'ready' && setState({ ...state, runtimeName: e.target.value })}
      />
      <div className="mt-5 flex justify-end">
        <Button onClick={submit} disabled={state.kind !== 'ready'}>
          {(state as State).kind === 'approving' ? 'approving…' : 'Approve and connect'}
        </Button>
      </div>
    </>
  )
}
