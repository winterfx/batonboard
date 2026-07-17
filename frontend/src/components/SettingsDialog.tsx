import { useEffect, useState, type ReactNode } from 'react'
import { ChevronRight } from 'lucide-react'
import { toast } from 'sonner'
import { api, type AppSettings } from '../api/client'
import { withBase } from '../lib/base'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogFooter,
} from '@/components/ui/dialog'
import {
  Collapsible, CollapsibleTrigger, CollapsibleContent,
} from '@/components/ui/collapsible'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

interface Props {
  isOpen: boolean
  onClose: () => void
  // Team-wide settings (webhook, integrations) are editable by the admin only.
  // Everyone else sees them read-only.
  isAdmin: boolean
}

// Section is a collapsible category inside the Settings dialog. The chevron
// rotates open via the same group-data trick the sidebar uses (AgentRail).
function Section({
  title, defaultOpen = true, destructive = false, children,
}: { title: string; defaultOpen?: boolean; destructive?: boolean; children: ReactNode }) {
  const [open, setOpen] = useState(defaultOpen)
  return (
    <Collapsible open={open} onOpenChange={setOpen} className="border-t pt-3">
      <CollapsibleTrigger
        className={`group/trigger flex w-full items-center text-[11px] font-medium uppercase tracking-wider ${
          destructive ? 'text-destructive' : 'text-muted-foreground/70'
        } hover:text-foreground`}
      >
        <ChevronRight className="mr-1 !size-3 shrink-0 stroke-[2.5] transition-transform duration-200 group-data-[panel-open]/trigger:rotate-90" />
        {title}
      </CollapsibleTrigger>
      <CollapsibleContent>
        <div className="flex flex-col gap-4 pt-3">{children}</div>
      </CollapsibleContent>
    </Collapsible>
  )
}

export function SettingsDialog({ isOpen, onClose, isAdmin }: Props) {
  const [webhookURL, setWebhookURL] = useState('')

  // Integrations
  const [jiraEmail, setJiraEmail] = useState('')
  const [jiraToken, setJiraToken] = useState('')
  const [jiraTokenSet, setJiraTokenSet] = useState(false)
  const [clearJiraToken, setClearJiraToken] = useState(false)
  const [githubToken, setGithubToken] = useState('')
  const [githubTokenSet, setGithubTokenSet] = useState(false)
  const [clearGithubToken, setClearGithubToken] = useState(false)

  const [saving, setSaving] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const [showReset, setShowReset] = useState(false)
  const [resetConfirm, setResetConfirm] = useState('')
  const [resetting, setResetting] = useState(false)

  const doReset = async () => {
    setResetting(true)
    try {
      await api.reset()
      // Everything (including the session) is gone — go to a clean login.
      window.location.assign(withBase('/'))
    } catch (err) {
      toast.error((err as Error)?.message || 'Reset failed')
      setResetting(false)
    }
  }

  useEffect(() => {
    if (!isOpen) return
    setLoaded(false)
    api.getSettings().then((s) => {
      setWebhookURL(s.teams_webhook_url)
      setJiraEmail(s.jira_email)
      setJiraTokenSet(s.jira_token_set)
      setGithubTokenSet(s.github_token_set)
      // Reset transient secret inputs each open.
      setJiraToken(''); setClearJiraToken(false)
      setGithubToken(''); setClearGithubToken(false)
      setLoaded(true)
    }).catch(() => {
      setLoaded(true)
    })
  }, [isOpen])

  const save = async () => {
    setSaving(true)
    try {
      const patch: Partial<AppSettings> = {
        teams_webhook_url: webhookURL.trim(),
        jira_email: jiraEmail.trim(),
      }
      // Token semantics: clear wins; else a typed value sets; else omit (keep).
      if (clearJiraToken) patch.clear_jira_token = true
      else if (jiraToken.trim()) patch.jira_api_token = jiraToken.trim()
      if (clearGithubToken) patch.clear_github_token = true
      else if (githubToken.trim()) patch.github_token = githubToken.trim()

      await api.updateSettings(patch)
      toast.success('Settings saved')
      onClose()
    } catch (err) {
      toast.error((err as Error)?.message || 'Failed to save settings')
    } finally {
      setSaving(false)
    }
  }

  // A token field is "managed" (placeholder shows it's set) when stored and
  // the user hasn't started typing or chosen to clear it.
  const jiraTokenPlaceholder = clearJiraToken
    ? 'Will be cleared on save'
    : jiraTokenSet ? '•••••••• (set — leave blank to keep)' : 'Jira API token'
  const githubTokenPlaceholder = clearGithubToken
    ? 'Will be cleared on save'
    : githubTokenSet ? '•••••••• (set — leave blank to keep)' : 'ghp_…'

  return (
    <>
    <Dialog open={isOpen} onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Settings</DialogTitle>
        </DialogHeader>
        {!loaded ? (
          <p className="py-4 text-sm text-muted-foreground">Loading…</p>
        ) : (
          <div className="flex max-h-[70vh] flex-col gap-2 overflow-y-auto py-2">
            {!isAdmin && (
              <p className="rounded-md bg-muted/60 px-3 py-2 text-xs text-muted-foreground">
                Team-wide settings can only be changed by an administrator. Shown here read-only.
              </p>
            )}
            <Section title="Team notifications">
              <p className="-mt-1 text-xs text-muted-foreground">
                Shared team-wide. When a task enters review, one card is posted
                to this channel, @mentioning the task's reviewers.
              </p>
              <div className="flex flex-col gap-2">
                <Label htmlFor="teams-webhook" className="text-xs font-medium text-foreground">Team Teams Webhook URL</Label>
                <Input
                  id="teams-webhook"
                  value={webhookURL}
                  onChange={(e) => setWebhookURL(e.target.value)}
                  disabled={!isAdmin}
                  placeholder="https://xxx.webhook.office.com/webhookb2/..."
                />
                <p className="text-xs text-muted-foreground">
                  Incoming webhook from your team's Teams channel. Use a{' '}
                  <span className="font-medium">Workflows</span> webhook — the legacy
                  connector webhook ignores @mentions.
                </p>
              </div>
            </Section>

            {/* Integrations */}
            <Section title="Integrations">
              <p className="-mt-1 text-xs text-muted-foreground">
                Shared team-wide. Used by watchers to pull the team's Jira issues
                and GitHub PRs.
              </p>

              {/* Jira (site is fixed to your-site.atlassian.net server-side) */}
              <div className="flex flex-col gap-2">
                <p className="text-xs font-medium text-foreground">Jira</p>
                <Input
                  value={jiraEmail}
                  onChange={(e) => setJiraEmail(e.target.value)}
                  disabled={!isAdmin}
                  placeholder="you@company.com"
                />
                <div className="flex items-center gap-2">
                  <Input
                    type="password"
                    value={jiraToken}
                    disabled={clearJiraToken || !isAdmin}
                    onChange={(e) => setJiraToken(e.target.value)}
                    placeholder={jiraTokenPlaceholder}
                  />
                  {isAdmin && (jiraTokenSet || clearJiraToken) && (
                    <Button
                      type="button" variant="link" size="sm" className="h-auto shrink-0 px-1"
                      onClick={() => { setClearJiraToken(!clearJiraToken); setJiraToken('') }}
                    >
                      {clearJiraToken ? 'Undo' : 'Clear'}
                    </Button>
                  )}
                </div>
                <p className="text-xs text-muted-foreground">
                  Generate an API token at{' '}
                  <a
                    href="https://id.atlassian.com/manage-profile/security/api-tokens"
                    target="_blank"
                    rel="noreferrer"
                    className="underline underline-offset-2 hover:text-foreground"
                  >
                    id.atlassian.com
                  </a>
                  .
                </p>
              </div>

              {/* GitHub */}
              <div className="flex flex-col gap-2">
                <p className="text-xs font-medium text-foreground">GitHub</p>
                <div className="flex items-center gap-2">
                  <Input
                    type="password"
                    value={githubToken}
                    disabled={clearGithubToken || !isAdmin}
                    onChange={(e) => setGithubToken(e.target.value)}
                    placeholder={githubTokenPlaceholder}
                  />
                  {isAdmin && (githubTokenSet || clearGithubToken) && (
                    <Button
                      type="button" variant="link" size="sm" className="h-auto shrink-0 px-1"
                      onClick={() => { setClearGithubToken(!clearGithubToken); setGithubToken('') }}
                    >
                      {clearGithubToken ? 'Undo' : 'Clear'}
                    </Button>
                  )}
                </div>
                <p className="text-xs text-muted-foreground">
                  Personal access token, repo scope.
                </p>
              </div>
            </Section>

            <Section title="Danger zone" defaultOpen={false} destructive>
              <div className="flex flex-col gap-2 rounded-lg border-2 border-destructive/30 bg-destructive/5 p-3">
                <p className="text-xs text-muted-foreground">
                  Reset wipes <span className="font-semibold">all</span> your data — tasks, agents,
                  watchers, reports — unpairs your daemons, and signs you out. Starts over
                  from scratch. Team-wide settings are not affected.
                </p>
                <Button
                  type="button"
                  variant="destructive"
                  size="sm"
                  className="self-start"
                  onClick={() => { setResetConfirm(''); setShowReset(true) }}
                >
                  Reset everything
                </Button>
              </div>
            </Section>
          </div>
        )}
        <DialogFooter>
          <Button variant="secondary" onClick={onClose} disabled={saving}>
            {isAdmin ? 'Cancel' : 'Close'}
          </Button>
          {isAdmin && (
            <Button onClick={save} disabled={saving || !loaded}>
              {saving ? 'Saving…' : 'Save'}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>

      <Dialog open={showReset} onOpenChange={(o) => !o && !resetting && setShowReset(false)}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>Reset everything?</DialogTitle>
          </DialogHeader>
          <div className="flex flex-col gap-3 py-1 text-sm">
            <p>
              This permanently deletes all your tasks, agents, watchers and reports,
              unpairs your daemons, and signs you out. This cannot be undone.
            </p>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="reset-confirm">Type <span className="font-mono font-semibold">RESET</span> to confirm</Label>
              <Input
                id="reset-confirm"
                value={resetConfirm}
                onChange={(e) => setResetConfirm(e.target.value)}
                placeholder="RESET"
                autoFocus
                disabled={resetting}
              />
            </div>
          </div>
          <DialogFooter>
            <Button variant="secondary" onClick={() => setShowReset(false)} disabled={resetting}>Cancel</Button>
            <Button
              variant="destructive"
              onClick={doReset}
              disabled={resetting || resetConfirm.trim() !== 'RESET'}
            >
              {resetting ? 'Resetting…' : 'Reset everything'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
