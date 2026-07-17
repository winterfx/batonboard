// Browser entry for the vendored tracecc bundle. Re-exports the pure
// transformation functions plus a high-level convenience that takes a
// JSONL string and returns a complete self-contained HTML string ready
// to be loaded via `Blob` + `URL.createObjectURL` + `window.open`.
//
// The upstream `generate-report.js` was patched (vendored copy only) to
// avoid static `fs`/`path` imports and to base64-encode via TextEncoder
// + btoa when Buffer isn't available — so importing it from a browser
// bundle Just Works under Vite.

import {
  parseJSONLString,
  buildRawCalls,
  buildConversations,
  buildRawEntries,
  generateHTML,
} from '../generate-report.js'

export { parseJSONLString, buildRawCalls, buildConversations, buildRawEntries }

// Top-level helper: text → HTML string. `displayName` is what shows up
// in the report's <title>; nothing reads the file system, this is
// purely a label.
export function renderReportHTML(jsonlText, displayName = 'report') {
  const entries = parseJSONLString(jsonlText)
  const rawCalls = buildRawCalls(entries)
  const conversations = buildConversations(entries)
  const rawEntries = buildRawEntries(entries)
  return generateHTML(rawCalls, conversations, rawEntries, displayName)
}
