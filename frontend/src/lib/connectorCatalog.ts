// Connector service catalog — the presentation layer that turns raw env-var
// names into human-shaped "connections". A plugin declares `services:
// ["jira"]` (or just env names that match a service's fields) and the UI
// renders a Jira card with labelled fields instead of SCREAMING_SNAKE rows.
//
// Deliberately a hand-maintained constant: it only needs entries for services
// the team actually connects. Env names with no catalog match degrade to raw
// variable rows — nothing is blocked by an incomplete catalog.

export interface ConnectorField {
  name: string // canonical env var name (what plugins reference / what we store)
  label: string
  type: 'secret' | 'string'
  optional?: boolean
  aliases?: string[]
  description?: string
}

export interface ConnectorService {
  id: string // matches requires.services entries
  label: string
  // lucide icon name, resolved by the consuming component
  icon: 'kanban' | 'github' | 'chart' | 'shield'
  helpUrl?: string
  fields: ConnectorField[]
}

export const CONNECTOR_CATALOG: ConnectorService[] = [
  {
    id: 'jira',
    label: 'Jira',
    icon: 'kanban',
    helpUrl: 'https://id.atlassian.com/manage-profile/security/api-tokens',
    fields: [
      { name: 'JIRA_API_TOKEN', label: 'API token', type: 'secret', aliases: ['ATLASSIAN_API_TOKEN'] },
      { name: 'JIRA_SITE', label: 'Site', type: 'string', optional: true, description: 'e.g. your-site' },
      { name: 'ATLASSIAN_EMAIL', label: 'Account email', type: 'string', optional: true },
    ],
  },
  {
    id: 'github',
    label: 'GitHub',
    icon: 'github',
    helpUrl: 'https://github.com/settings/tokens',
    fields: [
      { name: 'GITHUB_TOKEN', label: 'Personal access token', type: 'secret', aliases: ['GH_TOKEN'] },
    ],
  },
  {
    id: 'grafana',
    label: 'Grafana',
    icon: 'chart',
    fields: [
      { name: 'GRAFANA_API_KEY', label: 'API key', type: 'secret' },
      { name: 'GRAFANA_BASE_URL', label: 'Base URL', type: 'string', optional: true },
    ],
  },
  {
    id: 'rdsec',
    label: 'RDSec',
    icon: 'shield',
    fields: [
      { name: 'RDSEC_API_TOKEN', label: 'API token', type: 'secret' },
    ],
  },
]

export function serviceByID(id: string): ConnectorService | undefined {
  return CONNECTOR_CATALOG.find((s) => s.id === id)
}

// serviceForEnvName maps an env-var name to the catalog service that owns it
// (by field name or alias). This is how plugins that never declared
// `services` still get grouped under a service card.
export function serviceForEnvName(name: string): ConnectorService | undefined {
  return CONNECTOR_CATALOG.find((s) =>
    s.fields.some((f) => f.name === name || f.aliases?.includes(name)),
  )
}

// fieldForEnvName resolves a name (or alias) to its canonical field within a
// service, so status lookups and stores always use the canonical name.
export function fieldForEnvName(svc: ConnectorService, name: string): ConnectorField | undefined {
  return svc.fields.find((f) => f.name === name || f.aliases?.includes(name))
}
