// openReport fetches the archived task's cached JSONL transcript from
// the server, hands it to the vendored tracecc renderer to produce a
// self-contained HTML document, then opens that HTML in a new window.
//
// The rendered HTML is POSTed to /api/reports/preview which returns a
// one-shot token. Opening that http:// URL works in all environments
// including the Wails desktop WebView, which blocks blob: URLs.

import { renderReportHTML } from 'tracecc'
import { renderMessagesReportHTML } from './renderMessagesReport'
import { withBase } from './base'

/** Claude session JSONL frames carry a top-level `type`; our normalized
 *  Codex snapshot lines are `{role, kind, ...}` with no `type`. Sniff the
 *  first line to pick the right renderer. */
function isClaudeTranscript(jsonl: string): boolean {
  for (const raw of jsonl.split('\n')) {
    const line = raw.trim()
    if (!line) continue
    try { return typeof (JSON.parse(line) as { type?: unknown }).type === 'string' } catch { return false }
  }
  return false
}

// openReportFromURL fetches a cached report.jsonl from the given API path,
// renders it client-side, and opens the resulting HTML in a new tab. Shared by
// task reports and conversation reports — only the source URL differs.
async function openReportFromURL(path: string, title: string): Promise<void> {
  const res = await fetch(withBase(path), { credentials: 'include' })
  if (!res.ok) {
    throw new Error(`report_unavailable (${res.status})`)
  }
  const jsonl = await res.text()
  const html = isClaudeTranscript(jsonl)
    ? renderReportHTML(jsonl, title)
    : renderMessagesReportHTML(jsonl, title)
  // Store the rendered HTML server-side and open the returned http:// URL.
  // blob: URLs are blocked in WKWebView (Wails desktop webview).
  const storeRes = await fetch(withBase('/api/reports/preview'), {
    method: 'POST',
    credentials: 'include',
    headers: { 'Content-Type': 'text/html;charset=utf-8' },
    body: html,
  })
  if (!storeRes.ok) throw new Error(`preview_store_failed (${storeRes.status})`)
  const { token, native } = await storeRes.json() as { token: string; native: boolean }
  // Desktop build: the server already opened the file via OS `open` — nothing
  // more to do. Browser build: open the in-memory preview URL in a new tab.
  if (!native) {
    window.open(withBase(`/api/reports/preview/${token}`), '_blank', 'noopener')
  }
}

export function openReport(taskID: string, title: string): Promise<void> {
  return openReportFromURL(`/api/tasks/${encodeURIComponent(taskID)}/report.jsonl`, title || taskID)
}

// openConversationReport renders one agent's session transcript cached when a
// chat conversation was archived. Each agent keeps its own session, so the
// caller picks which via sessionID (see api.conversationReports).
export function openConversationReport(convID: string, sessionID: string, title: string): Promise<void> {
  const url = `/api/conversations/${encodeURIComponent(convID)}/report.jsonl?session=${encodeURIComponent(sessionID)}`
  return openReportFromURL(url, title || convID)
}
