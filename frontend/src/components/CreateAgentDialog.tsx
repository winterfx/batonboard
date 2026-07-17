import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'
import { Command } from 'cmdk'
import { Check, ChevronsUpDown, Circle } from 'lucide-react'
import { api, ApiError, availableHarnesses, pluginSupportedHarnesses, type Agent, type CCSwitchModel } from '../api/client'
import type { RuntimeState } from '../hooks/useDashboardWS'
import { cn } from '../lib/utils'
import { CapabilitiesPicker } from './CapabilitiesPicker'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogFooter,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from '@/components/ui/select'

interface Props {
  isOpen: boolean
  onClose: () => void
  // onSaved fires after a successful create or edit so the caller can refresh.
  onSaved: () => void
  // agent, when set, switches the dialog into edit mode: fields are prefilled
  // and submit PATCHes the existing agent instead of creating a new one.
  agent?: Agent | null
  // runtimes is used to derive which harnesses are available (codex requires
  // an online runtime that advertises the "codex" capability kind).
  runtimes?: Map<string, RuntimeState>
}

// CreateAgentDialog edits a portable agent manifest. Layout mirrors the
// original create flow (Who / Where / Execution / Optional); the only change
// is that an agent is no longer bound to a runtime — there's no runtime or
// CLI-kind picker, and "where" is now the git repo the agent works on rather
// than a machine-local working directory. The workspace is built from this
// manifest at task dispatch on whatever runtime is chosen then.
//
// Passing an `agent` flips it to edit mode (same form, PATCH on submit).
export function CreateAgentDialog({ isOpen, onClose, onSaved, agent, runtimes }: Props) {
  const editing = !!agent
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [capabilities, setCapabilities] = useState<string[]>([])
  const [visibility, setVisibility] = useState<'private' | 'public'>('private')
  const [maxConcurrent, setMaxConcurrent] = useState(3)
  const [sandbox, setSandbox] = useState(false)
  const [model, setModel] = useState('')
  const [harness, setHarness] = useState<'claude' | 'codex'>('claude')
  const [submitting, setSubmitting] = useState(false)
  const [ccModels, setCcModels] = useState<CCSwitchModel[]>([])
  const [ccProxyEnabled, setCcProxyEnabled] = useState(false)

  // Derived: which harnesses are available given current online runtimes.
  const availHarnesses = availableHarnesses(runtimes?.values() ?? [].values())
  // Derived: which harnesses have at least one online runtime with plugin support.
  const pluginHarnesses = pluginSupportedHarnesses(runtimes?.values() ?? [].values())

  const reset = () => {
    setName(''); setDescription(''); setVisibility('private')
    setCapabilities([]); setMaxConcurrent(3); setSandbox(false); setModel('')
    setHarness('claude')
  }

  // Sync form state whenever the dialog opens: prefill from the agent in edit
  // mode, or clear to defaults for a fresh create.
  useEffect(() => {
    if (!isOpen) return
    if (agent) {
      setName(agent.name)
      setDescription(agent.description ?? '')
      setCapabilities(agent.capabilities ?? [])
      setVisibility(agent.visibility)
      setMaxConcurrent(agent.max_concurrent || 3)
      setSandbox(agent.sandbox)
      setModel(agent.model ?? '')
      setHarness(agent.harness ?? 'claude')
    } else {
      reset()
    }
  }, [isOpen, agent])

  // Model catalog follows the selected harness: claude → cc-switch/gateway,
  // codex → provider gateway or static catalog (Task 3's endpoint semantics).
  useEffect(() => {
    if (!isOpen) return
    let stale = false
    api.ccswitchModels(harness).then((r) => {
      if (stale) return
      setCcProxyEnabled(r.proxy_enabled)
      setCcModels(r.models ?? [])
    }).catch(() => {
      if (stale) return
      setCcProxyEnabled(false)
      setCcModels([])
    })
    return () => { stale = true }
  }, [isOpen, harness])

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!name.trim()) {
      toast.error('Name is required.')
      return
    }
    setSubmitting(true)
    try {
      const isCodex = harness === 'codex'
      const input = {
        name: name.trim(),
        description: description.trim() || undefined,
        capabilities,
        visibility,
        max_concurrent: maxConcurrent,
        sandbox: isCodex ? false : sandbox,
        // With the cc-switch proxy off the model must stay empty (backend
        // PATCH clears the stored value when the field is omitted).
        model: ccProxyOff ? undefined : model.trim() || undefined,
        harness,
      }
      if (agent) {
        await api.updateAgent(agent.id, input)
      } else {
        await api.createAgent(input)
      }
      onSaved()
      if (!agent) reset()
    } catch (err) {
      showCreateAgentError(err)
    } finally {
      setSubmitting(false)
    }
  }

  // Detect if the harness changed from the original (edit mode only).
  const harnessChanged = editing && agent && (agent.harness ?? 'claude') !== harness

  // When cc-switch is installed but its proxy is off, the provider-routed
  // model ids in its list would be passed straight to the Anthropic API and
  // fail — so the model field is hidden and forced empty; the agent runs on
  // Claude's default model.
  const ccProxyOff = harness !== 'codex' && ccModels.length > 0 && !ccProxyEnabled

  return (
    <Dialog open={isOpen} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="w-[min(90vw,820px)] sm:max-w-none max-h-[90vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{editing ? 'Edit agent' : 'Create agent'}</DialogTitle>
        </DialogHeader>
        <form onSubmit={submit} className="flex flex-col gap-6">
          <Section title="Who">
            <Field label="Name">
              <Input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="e.g. pct-triage-bot"
                autoFocus
              />
            </Field>

            <Field
              label="Harness"
              hint={harness === 'codex' ? 'Codex harness — sandbox 不可用（Claude 专属）。' : undefined}
            >
              <div className="flex flex-col gap-1.5">
                <Select
                  value={harness}
                  onValueChange={(v) => setHarness(v as 'claude' | 'codex')}
                >
                  <SelectTrigger className="w-40">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="claude">claude</SelectItem>
                    <SelectItem value="codex">codex</SelectItem>
                  </SelectContent>
                </Select>
                {!availHarnesses.has(harness) && (
                  <p className="text-[11px] leading-snug text-amber-600">
                    当前没有在线 runtime 装有 {harness} — 任务将等待相应 runtime 上线后才能派发。
                  </p>
                )}
                {harnessChanged && (
                  <p className="text-[11px] leading-snug text-amber-600">
                    更改 harness 将重置该 agent 的会话记忆
                  </p>
                )}
              </div>
            </Field>

            <Field
              label="Visibility"
              hint={visibility === 'public'
                ? "Public — this agent shows up in everyone's agent list (read-only to others)."
                : 'Private — only you can see this agent.'}
            >
              <div className="inline-flex rounded-md border border-border p-0.5">
                {(['private', 'public'] as const).map((v) => (
                  <button
                    key={v}
                    type="button"
                    onClick={() => setVisibility(v)}
                    className={cn(
                      'rounded px-3 py-1 text-xs font-medium capitalize transition-colors',
                      visibility === v ? 'bg-brand/10 text-brand' : 'text-muted-foreground hover:bg-accent',
                    )}
                  >
                    {v}
                  </button>
                ))}
              </div>
            </Field>
          </Section>

          <Section title="Execution">
            <Field
              label="Model"
              hint={
                harness === 'codex'
                  ? ccProxyEnabled
                    ? 'Provider 网关模型列表（/v1/models）。可在搜索框直接输入任意模型名。'
                    : '内置常见 Codex 模型；可在搜索框直接输入任意模型名。'
                  : ccProxyEnabled
                    ? 'cc-switch proxy is active — select a model to route this agent to a specific provider. Leave empty to use the proxy default.'
                    : ccModels.length > 0
                      ? 'cc-switch proxy 已关闭 — 将使用 Claude 默认模型（第三方模型仅在 proxy 开启时可用）。'
                      : 'cc-switch not detected. Enter a model name manually, or leave empty to use Claude\'s default.'
              }
            >
              {harness !== 'codex' && ccProxyOff ? (
                <div className="flex flex-col gap-1.5">
                  <div className="flex items-center gap-2">
                    <div className="flex h-9 w-full items-center rounded-md border border-input bg-muted/40 px-3 text-sm italic text-muted-foreground">
                      Claude default model
                    </div>
                    <span
                      className="flex shrink-0 items-center gap-1 text-[10px] font-medium text-muted-foreground"
                      title="cc-switch proxy inactive"
                    >
                      <Circle className="size-2 fill-current" />
                      proxy off
                    </span>
                  </div>
                  {model.trim() !== '' && (
                    <p className="text-[11px] leading-snug text-amber-600">
                      保存时将清除已选模型 "{model}"（proxy 已关闭，该模型无法路由）。
                    </p>
                  )}
                </div>
              ) : (
                <ModelCombobox
                  value={model}
                  onChange={setModel}
                  models={ccModels}
                  proxyOn={harness === 'codex' ? ccProxyEnabled : true}
                />
              )}
            </Field>

            <Field
              label="Max concurrent tasks"
              hint="How many tasks this agent can run in parallel (1–5). Each task runs in its own isolated workspace, so concurrent tasks won't collide on git or files; the cap really protects your machine's CPU / RAM."
            >
              <Input
                type="number"
                min={1}
                max={5}
                value={maxConcurrent}
                onChange={(e) => setMaxConcurrent(Math.max(1, Math.min(5, Number(e.target.value) || 1)))}
                className="w-20"
              />
            </Field>

            {harness !== 'codex' && (
              <Field
                label="Filesystem sandbox"
                hint="When on, the daemon runs this agent's CLI in an OS-level sandbox: it can only write inside the task workspace and ~/.claude — everything else is read-only."
              >
                <label className="flex cursor-pointer items-center gap-2.5 px-0.5">
                  <Switch checked={sandbox} onCheckedChange={setSandbox} aria-label="Filesystem sandbox" />
                  <span className="text-sm font-medium">Restrict filesystem writes</span>
                </label>
              </Field>
            )}
          </Section>

          <Section title="Optional">
            <Field
              label="Description"
              hint="Written to the task workspace's CLAUDE.md as an ## Agent Role section. Claude picks this up on every task run as the agent's standing instructions."
            >
              <Textarea
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                rows={3}
                placeholder="Agent role, capabilities, constraints…"
              />
            </Field>

            <div className="flex flex-col gap-1.5">
              <CapabilitiesPicker selected={capabilities} onChange={setCapabilities} />
              <p className="text-[11px] leading-snug text-muted-foreground">
                Plugins from your synced marketplace sources. Checked plugins are installed into the task workspace at dispatch.
              </p>
              {!pluginHarnesses.has(harness) && (
                <p className="text-[11px] leading-snug text-amber-600">
                  当前没有在线 runtime 支持 {harness} 的 plugin capabilities — 已选 capabilities 将在支持的 runtime 上线后生效。
                </p>
              )}
            </div>
          </Section>

          <DialogFooter>
            <Button type="button" variant="secondary" onClick={onClose} disabled={submitting}>Cancel</Button>
            <Button type="submit" disabled={submitting}>
              {submitting
                ? (editing ? 'Saving…' : 'Creating…')
                : (editing ? 'Save' : 'Create')}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// ModelCombobox shows a searchable dropdown of models.
// Rendering rules per harness:
//   • claude  — shown when the cc-switch proxy is active or when no proxy is
//               configured at all (cc-switch absent); when the proxy exists
//               but is off, the caller substitutes a static placeholder.
//   • codex   — always shown, populated from the static Codex catalog.
// Falls back to a free-text input when the model list is empty (gateway not
// reachable, catalog unreadable, etc.).
function ModelCombobox({
  value,
  onChange,
  models,
  proxyOn,
}: {
  value: string
  onChange: (v: string) => void
  models: CCSwitchModel[]
  proxyOn?: boolean
}) {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState('')
  const inputRef = useRef<HTMLInputElement>(null)

  const filtered = search
    ? models.filter(
        (m) =>
          m.id.toLowerCase().includes(search.toLowerCase()) ||
          m.name.toLowerCase().includes(search.toLowerCase()),
      )
    : models

  if (models.length === 0) {
    return (
      <Input
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder="e.g. claude-opus-4-8, deepseek-v3"
        className="font-mono"
      />
    )
  }

  return (
    <Popover open={open} onOpenChange={(o) => { setOpen(o); if (o) setTimeout(() => inputRef.current?.focus(), 0) }}>
      <div className="flex items-center gap-2">
        <PopoverTrigger
          className={cn(
            'flex h-9 w-full items-center justify-between rounded-md border border-input bg-background px-3 py-2 text-sm ring-offset-background',
            'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2',
            'hover:bg-accent/50',
            !value && 'text-muted-foreground',
          )}
        >
          <span className="font-mono truncate">
            {value ? value : 'Select model…'}
          </span>
          <ChevronsUpDown className="ml-2 size-3.5 shrink-0 text-muted-foreground" />
        </PopoverTrigger>
        {proxyOn && (
          <span
            className="flex items-center gap-1 text-[10px] font-medium shrink-0 text-green-600"
            title="provider gateway active"
          >
            <Circle className="size-2 fill-current text-green-500" />
            proxy on
          </span>
        )}
      </div>
      <PopoverContent className="w-[340px] p-0" align="start">
        <Command shouldFilter={false}>
          <div className="flex items-center border-b px-3">
            <Command.Input
              ref={inputRef}
              value={search}
              onValueChange={setSearch}
              placeholder="Search models…"
              className="flex h-9 w-full bg-transparent py-2 text-sm outline-none placeholder:text-muted-foreground"
            />
          </div>
          <Command.List className="max-h-[280px] overflow-y-auto p-1">
            <Command.Item
              value="__clear__"
              onSelect={() => { onChange(''); setOpen(false); setSearch('') }}
              className={cn(
                'flex cursor-pointer items-center rounded px-2 py-1.5 text-xs text-muted-foreground',
                'hover:bg-accent aria-selected:bg-accent',
              )}
            >
              <span className="italic">— no model (proxy default)</span>
            </Command.Item>
            {search.trim() !== '' && !models.some((m) => m.id === search.trim()) && (
              <Command.Item
                value={`__use__${search}`}
                onSelect={() => { onChange(search.trim()); setOpen(false); setSearch('') }}
                className={cn(
                  'flex cursor-pointer items-center rounded px-2 py-1.5 text-xs',
                  'hover:bg-accent aria-selected:bg-accent',
                )}
              >
                <span className="font-mono">使用 "{search.trim()}"</span>
              </Command.Item>
            )}
            {filtered.map((m) => (
              <Command.Item
                key={m.id}
                value={m.id}
                onSelect={(v) => { onChange(v); setOpen(false); setSearch('') }}
                className={cn(
                  'flex cursor-pointer items-center gap-2 rounded px-2 py-1.5 text-xs',
                  'hover:bg-accent aria-selected:bg-accent',
                )}
              >
                <Check className={cn('size-3 shrink-0', value === m.id ? 'opacity-100' : 'opacity-0')} />
                <span className="font-mono">{m.id}</span>
                <span className="ml-auto text-muted-foreground truncate">{m.name}</span>
              </Command.Item>
            ))}
            {filtered.length === 0 && (
              <p className="py-4 text-center text-xs text-muted-foreground">No models match.</p>
            )}
          </Command.List>
        </Command>
      </PopoverContent>
    </Popover>
  )
}

// showCreateAgentError surfaces server-side error codes as toasts.
function showCreateAgentError(err: unknown) {
  if (err instanceof ApiError) {
    const msg = err.detail || err.code
    toast.error(msg.length > 140 ? msg.slice(0, 140) + '…' : msg)
    return
  }
  toast.error((err as Error)?.message || 'create failed')
}

function Field({
  label, hint, children,
}: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-1.5">
      <Label className="text-xs font-medium text-foreground">{label}</Label>
      {children}
      {hint && <p className="text-[11px] leading-snug text-muted-foreground">{hint}</p>}
    </div>
  )
}

function Section({
  title, children,
}: { title: string; children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-4">
      <h3 className="border-b border-border pb-1.5 text-[10px] font-semibold uppercase tracking-wider text-muted-foreground">
        {title}
      </h3>
      {children}
    </section>
  )
}
