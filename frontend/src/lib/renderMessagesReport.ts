// renderMessagesReport turns the normalized message JSONL we cache for
// Codex (and other non-Claude) tasks at archive time into a self-contained
// HTML document — the Codex counterpart to tracecc's renderReportHTML
// (which only understands Claude's stream-json). Each line is one message:
//   { role, kind, name, content, meta, created_at }
// produced by the server's cacheMessagesReport.

interface ReportMessage {
  role?: string
  kind?: string
  name?: string
  content?: string
  meta?: { command?: unknown; query?: unknown; input?: unknown } | null
  created_at?: string
}

function esc(s: string): string {
  return s
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
}

/** Pull a tool's displayable argument from content or meta (command/query/input). */
function toolBody(m: ReportMessage): string {
  if (m.content) return m.content
  const meta = m.meta
  if (!meta || typeof meta !== 'object') return ''
  const val = meta.command ?? meta.query ?? meta.input
  if (val == null) return ''
  return typeof val === 'string' ? val : JSON.stringify(val, null, 2)
}

function renderMessage(m: ReportMessage): string {
  const kind = m.kind || 'text'
  const role = m.role || 'agent'

  if (kind === 'error') {
    return `<div class="msg error"><div class="label">Error</div><pre>${esc(m.content || '')}</pre></div>`
  }
  if (kind === 'tool_use' || kind === 'tool_result') {
    const label = m.name || (kind === 'tool_use' ? 'tool' : 'result')
    const body = toolBody(m)
    return `<div class="msg tool"><div class="label">${esc(label)}</div>${body ? `<pre>${esc(body)}</pre>` : ''}</div>`
  }
  // plain text (user or agent)
  if (!m.content) return ''
  return `<div class="msg ${role === 'user' ? 'user' : 'agent'}"><div class="bubble">${esc(m.content)}</div></div>`
}

export function renderMessagesReportHTML(jsonl: string, title: string): string {
  const body = jsonl
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean)
    .map((l) => {
      try { return renderMessage(JSON.parse(l) as ReportMessage) } catch { return '' }
    })
    .join('\n')

  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>${esc(title)}</title>
<style>
  :root { color-scheme: light dark; }
  body { margin: 0; padding: 2rem 1rem; background: #f7f5f0; color: #1c1917;
         font: 15px/1.6 -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; }
  main { max-width: 820px; margin: 0 auto; }
  h1 { font-size: 1.25rem; margin: 0 0 1.5rem; }
  .msg { margin: 0 0 0.9rem; display: flex; flex-direction: column; }
  .msg.user { align-items: flex-end; }
  .bubble { max-width: 80%; padding: 0.55rem 0.8rem; border: 2px solid #d6d3cd; border-radius: 6px;
            background: #fff; box-shadow: 2px 2px 0 #d6d3cd; white-space: pre-wrap; word-break: break-word; }
  .msg.user .bubble { background: #efe9df; }
  .label { font-size: 0.72rem; font-weight: 700; color: #78716c; margin-bottom: 0.2rem; text-transform: uppercase; letter-spacing: 0.03em; }
  pre { margin: 0; padding: 0.55rem 0.8rem; border: 1px dashed #d6d3cd; border-radius: 6px;
        background: #efece6; color: #57534e; font: 12px/1.5 "SFMono-Regular", ui-monospace, Menlo, monospace;
        white-space: pre-wrap; word-break: break-word; overflow-x: auto; }
  .msg.error .label { color: #b91c1c; }
  .msg.error pre { border-color: #fca5a5; background: #fef2f2; color: #b91c1c; }
  @media (prefers-color-scheme: dark) {
    body { background: #1c1917; color: #e7e5e4; }
    .bubble { background: #292524; border-color: #44403c; box-shadow: 2px 2px 0 #44403c; }
    .msg.user .bubble { background: #3a3531; }
    pre { background: #292524; border-color: #44403c; color: #a8a29e; }
  }
</style>
</head>
<body><main><h1>${esc(title)}</h1>${body || '<p>No messages.</p>'}</main></body>
</html>`
}
