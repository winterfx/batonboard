// Hand-written types for the vendored tracecc browser entry. The
// upstream JS has no types of its own; we declare just the shape the
// batonboard frontend imports. If we ever import more, extend here.

// `entries` is loosely typed — the parsers handle both Anthropic API
// proxy logs and Claude Code session JSONLs, with shape variation.
// `unknown[]` keeps the public surface honest.
export function parseJSONLString(content: string): unknown[]
export function buildRawCalls(entries: unknown[]): unknown[]
export function buildConversations(entries: unknown[]): unknown[]
export function buildRawEntries(entries: unknown[]): unknown[]

// Convenience: parse + build + render in one shot. Returns a complete
// self-contained HTML document string.
export function renderReportHTML(jsonlText: string, displayName?: string): string
