package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/winterfx/batonboard/backend-go/internal/db"
)

// Handoff baton. Chat-mode agents each keep their own claude session, so an
// agent woken after others ran would otherwise only see files, not what the
// other agents concluded. buildHandoffBaton assembles a bounded, natural-
// language catch-up from the messages we already persist — the "what happened
// while you were away" the next agent reads before its turn. It is prepended
// to the prompt sent to claude, never persisted.
//
// Included (high signal): user messages addressed to OTHER agents (intent) and
// other agents' text replies (conclusions), in order; plus a compact per-turn
// "touched files" note derived from Write/Edit tool calls. Excluded: raw
// tool_use/tool_result dumps, thinking (not stored), this agent's own history
// (already in its --resume session), errors, and the current prompt.
//
// Entries longer than maxBatonTextChar are truncated in the baton itself; the
// truncation cites the source message id so the agent can pull the full text
// on demand via the fetch_message team tool (which reads the same
// conversation_messages rows this baton was rendered from).
//
// The gap each agent gets is tracked by a per-(conversation, agent) delivery
// cursor (conversation_baton_cursors), advanced after successful dispatch —
// see buildHandoffBaton and advanceBatonCursor.

const (
	batonCharBudget  = 4000 // total rune budget for baton entry lines; older entries beyond it are dropped
	maxBatonTextChar = 400  // per-entry text cap
	// maxBatonNewestChar is the relaxed cap for the baton's newest entry —
	// usually the delegator's fresh conclusion or the user's latest intent,
	// disproportionately load-bearing for the turn being dispatched. Older
	// entries stay tight (fetch_message recovers them on demand).
	maxBatonNewestChar = 1200
	batonHeader        = "[本对话中你上次回复后发生的事 —— 仅供参考,需要细节可调 fetch_history / fetch_message 工具,或重读文件:]"
)

// batonEntry is one transcript entry, rendered lazily so the text cap can
// vary by position (the baton relaxes its newest entry). anchorAt/anchorID
// identify the entry's oldest source row — fetch_history's pagination cursor;
// the baton itself ignores them.
type batonEntry struct {
	head     string // "你:" / "你 → @x:" / "@author〔改动:…〕"
	body     string // full untruncated text; "" = head-only (files-only turn)
	agent    bool   // agent entries join head+body with ":\n  ", user heads end in ":" already
	msgID    string // id cited by the truncation annotation
	anchorAt string
	anchorID string
}

// render assembles the entry's line, truncating the body at textCap runes.
func (e batonEntry) render(textCap int) string {
	if e.body == "" {
		return e.head
	}
	body := capEntryText(e.body, e.msgID, textCap)
	if e.agent {
		return e.head + ":\n  " + body
	}
	return e.head + body
}

// buildHandoffBaton returns the catch-up block for agentID's upcoming turn
// and the delivery cursor to advance to once the turn is actually dispatched —
// ("", "") when there's nothing relevant since the agent's last catch-up.
//
// The gap is anchored on the agent's delivery cursor (how far the transcript
// was last shown to it), NOT on its own last reply's timestamp: with parallel
// stages a sibling's reply can be persisted before this agent's own reply, and
// a reply-time anchor would skip it forever. The caller advances the cursor
// via advanceBatonCursor only after a successful dispatch, so a failed
// dispatch re-delivers the same gap next time.
func (s *Server) buildHandoffBaton(ctx context.Context, conversationID, agentID string) (string, string) {
	// The raw/default agent (empty id) has no agents row, so its own rows are
	// the role='agent' rows with a NULL author. Named agents key on their
	// author_agent_id.
	isRaw := agentID == ""
	const selectCols = `
		SELECT m.id, m.role, m.kind, m.content, m.name, m.meta, m.created_at,
		       aa.name AS author_name, ta.name AS target_name
		FROM conversation_messages m
		LEFT JOIN agents aa ON aa.id = m.author_agent_id
		LEFT JOIN agents ta ON ta.id = m.target_agent_id
		WHERE m.conversation_id = ?
		  AND m.role IN ('user','agent')
		  AND (? = '' OR m.created_at > ?)`

	since, hasCursor := s.batonCursor(ctx, conversationID, agentID)
	var rows *sql.Rows
	var err error
	if isRaw {
		if !hasCursor {
			// Legacy anchor for conversations from before the cursor table:
			// the agent's own last reply. Kept only as a migration fallback —
			// it has the parallel-stage blind spot the cursor exists to fix.
			_ = s.db.QueryRowContext(ctx,
				`SELECT COALESCE(MAX(created_at), '') FROM conversation_messages
				 WHERE conversation_id = ? AND role='agent' AND author_agent_id IS NULL`, conversationID).Scan(&since)
		}
		// Gap excludes the raw agent's own rows (agent rows with NULL author).
		rows, err = s.db.QueryContext(ctx, selectCols+`
		  AND NOT (m.role='agent' AND m.author_agent_id IS NULL)
		ORDER BY m.created_at`, conversationID, since, since)
	} else {
		if !hasCursor {
			_ = s.db.QueryRowContext(ctx,
				`SELECT COALESCE(MAX(created_at), '') FROM conversation_messages
				 WHERE conversation_id = ? AND author_agent_id = ?`, conversationID, agentID).Scan(&since)
		}
		// Gap excludes this agent's own rows; keeps user intents + other agents.
		rows, err = s.db.QueryContext(ctx, selectCols+`
		  AND (m.author_agent_id IS NULL OR m.author_agent_id <> ?)
		ORDER BY m.created_at`, conversationID, since, since, agentID)
	}
	if err != nil {
		return "", ""
	}
	defer func() { _ = rows.Close() }()

	scanned, maxSeen := scanTranscriptRows(rows)
	entries := renderTranscriptEntries(scanned)

	if len(entries) == 0 {
		// Nothing rendered, but tool-only gaps can still move maxSeen; return
		// it so the cursor skips those rows instead of re-scanning them.
		return "", maxSeen
	}
	// Render newest-relaxed: the last entry gets maxBatonNewestChar, the rest
	// maxBatonTextChar. Then keep the most recent lines that fit the char
	// budget (the newest always survives); point at fetch_history for the rest.
	rendered := make([]string, len(entries))
	for i, e := range entries {
		textCap := maxBatonTextChar
		if i == len(entries)-1 {
			textCap = maxBatonNewestChar
		}
		rendered[i] = e.render(textCap)
	}
	cut := len(rendered) - 1
	used := len([]rune(rendered[len(rendered)-1]))
	for i := len(rendered) - 2; i >= 0; i-- {
		used += len([]rune(rendered[i]))
		if used > batonCharBudget {
			break
		}
		cut = i
	}
	kept := rendered[cut:]
	lines := make([]string, 0, len(kept)+1)
	if cut > 0 {
		lines = append(lines, fmt.Sprintf("…（更早的 %d 条已省略,需要时可调 fetch_history 工具拉取）", cut))
	}
	lines = append(lines, kept...)
	return batonHeader + "\n" + strings.Join(lines, "\n"), maxSeen
}

// transcriptRow is one conversation_messages row fed to renderTranscriptEntries.
type transcriptRow struct {
	id, role, kind, content, name, meta, createdAt, authorName, targetName string
}

// scanTranscriptRows drains a query over the baton's SELECT columns. maxSeen
// is the newest created_at scanned — the delivery-cursor candidate. Rows later
// dropped by rendering or the char budget still count as delivered, matching
// the window's "older context is gone" semantics (fetch_history is the
// recovery path).
func scanTranscriptRows(rows *sql.Rows) ([]transcriptRow, string) {
	var out []transcriptRow
	var maxSeen string
	for rows.Next() {
		var id, role, kind, content, name, meta, createdAt, authorName, targetName sql.NullString
		if err := rows.Scan(&id, &role, &kind, &content, &name, &meta, &createdAt, &authorName, &targetName); err != nil {
			continue
		}
		if createdAt.String > maxSeen {
			maxSeen = createdAt.String
		}
		out = append(out, transcriptRow{
			id: id.String, role: role.String, kind: kind.String, content: content.String,
			name: name.String, meta: meta.String, createdAt: createdAt.String,
			authorName: authorName.String, targetName: targetName.String,
		})
	}
	return out, maxSeen
}

// renderTranscriptEntries turns chronological transcript rows into entries:
// user rows become intents (你: / 你 → @x:), consecutive agent rows by the
// same author fold into one @author〔改动:…〕turn. tool_result / error rows
// are skipped by design. Bodies are kept untruncated here — callers cap at
// render() time (the baton relaxes its newest entry, fetch_history caps
// uniformly), with over-cap text annotated by a fetch_message pointer.
func renderTranscriptEntries(rows []transcriptRow) []batonEntry {
	type turn struct {
		author   string
		firstID  string // id of the turn's first text row; keys the truncation annotation
		anchorAt string // created_at of the turn's first row of any kind —
		anchorID string // with anchorID, fetch_history's pagination anchor
		text     strings.Builder
		files    []string
		seen     map[string]bool
	}
	var entries []batonEntry
	var cur *turn
	flush := func() {
		if cur == nil {
			return
		}
		var head string
		if len(cur.files) > 0 {
			head = fmt.Sprintf("@%s〔改动:%s〕", cur.author, strings.Join(cur.files, "、"))
		} else {
			head = "@" + cur.author
		}
		body := strings.TrimSpace(cur.text.String())
		if body != "" || len(cur.files) > 0 {
			entries = append(entries, batonEntry{
				head: head, body: body, agent: true, msgID: cur.firstID,
				anchorAt: cur.anchorAt, anchorID: cur.anchorID,
			})
		}
		cur = nil
	}
	for _, r := range rows {
		if r.role == "user" {
			flush()
			head := "你:"
			if r.targetName != "" {
				head = fmt.Sprintf("你 → @%s:", r.targetName)
			}
			entries = append(entries, batonEntry{
				head: head, body: strings.TrimSpace(r.content), msgID: r.id,
				anchorAt: r.createdAt, anchorID: r.id,
			})
			continue
		}
		author := r.authorName
		if author == "" {
			author = "agent"
		}
		if cur == nil || cur.author != author {
			flush()
			cur = &turn{author: author, seen: map[string]bool{}, anchorAt: r.createdAt, anchorID: r.id}
		}
		switch r.kind {
		case "text":
			if cur.firstID == "" {
				cur.firstID = r.id
			}
			if cur.text.Len() > 0 {
				cur.text.WriteByte('\n')
			}
			cur.text.WriteString(r.content)
		case "tool_use":
			for _, f := range touchedFiles(r.name, r.meta) {
				if !cur.seen[f] {
					cur.seen[f] = true
					cur.files = append(cur.files, f)
				}
			}
		}
		// tool_result / error: skipped by design.
	}
	flush()
	return entries
}

// batonCursor reads agentID's delivery cursor for the conversation. ok=false
// means the cursor row doesn't exist yet (conversation predates the cursor
// table, or the agent was never dispatched) — callers fall back to the legacy
// own-last-reply anchor.
func (s *Server) batonCursor(ctx context.Context, conversationID, agentID string) (cursor string, ok bool) {
	err := s.db.QueryRowContext(ctx,
		`SELECT last_delivered_at FROM conversation_baton_cursors
		 WHERE conversation_id = ? AND agent_id = ?`, conversationID, agentID).Scan(&cursor)
	if err != nil {
		return "", false
	}
	return cursor, true
}

// advanceBatonCursor records that the transcript up to deliveredAt has been
// shown to agentID. Call it only after the turn carrying the baton was
// actually dispatched. Monotonic: a concurrent turn can't move the cursor
// backwards. deliveredAt "" is a no-op (empty gap).
func (s *Server) advanceBatonCursor(ctx context.Context, conversationID, agentID, deliveredAt string) {
	if deliveredAt == "" {
		return
	}
	var stmt string
	if s.dialect == db.MySQL {
		stmt = `INSERT INTO conversation_baton_cursors (conversation_id, agent_id, last_delivered_at, updated_at)
			VALUES (?, ?, ?, ?)
			ON DUPLICATE KEY UPDATE
			  last_delivered_at = IF(VALUES(last_delivered_at) > last_delivered_at, VALUES(last_delivered_at), last_delivered_at),
			  updated_at = VALUES(updated_at)`
	} else {
		stmt = `INSERT INTO conversation_baton_cursors (conversation_id, agent_id, last_delivered_at, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(conversation_id, agent_id) DO UPDATE SET
			  last_delivered_at = MAX(excluded.last_delivered_at, last_delivered_at),
			  updated_at = excluded.updated_at`
	}
	if _, err := s.db.ExecContext(ctx, stmt, conversationID, agentID, deliveredAt, db.NowISO()); err != nil {
		slog.Warn("advance baton cursor failed", "conversation", conversationID, "agent", agentID, "err", err)
	}
}

// capEntryText caps one entry's text for inline transcript use. Over-cap text
// is truncated and annotated with the source message id — the fetch_message
// team tool returns the full row on demand.
func capEntryText(text, msgID string, textCap int) string {
	if len([]rune(text)) <= textCap {
		return text
	}
	return capText(text, textCap) +
		fmt.Sprintf("\n  （内容过长已截断,全文可调 fetch_message,id=%q）", msgID)
}

// touchedFiles returns basenames of files mutated by a tool_use event.
// Preference order:
//  1. meta has non-empty "locations" array AND "tool_kind"=="edit" → basenames
//     of ALL locations (works for both codex file_change and enriched claude events).
//  2. Legacy: tool name is one of Write/Edit/MultiEdit/NotebookEdit and meta
//     carries a path under file_path/notebook_path/path → single basename.
//  3. Anything else → nil.
//
// meta is the tool input JSON the daemon forwards on tool_use events.
func touchedFiles(name, meta string) []string {
	if meta == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(meta), &m); err != nil {
		return nil
	}

	// Preference 1: enriched locations metadata.
	if tk, _ := m["tool_kind"].(string); tk == "edit" {
		if rawLocs, ok := m["locations"]; ok {
			locs, _ := rawLocs.([]any)
			if len(locs) > 0 {
				out := make([]string, 0, len(locs))
				for _, l := range locs {
					if s, ok := l.(string); ok && s != "" {
						out = append(out, filepath.Base(s))
					}
				}
				if len(out) > 0 {
					return out
				}
			}
		}
	}

	// Preference 2: legacy name-based sniffing.
	switch name {
	case "Write", "Edit", "MultiEdit", "NotebookEdit":
	default:
		return nil
	}
	// Look for the path inside meta.input (new-style) or directly in meta (old-style).
	search := m
	if inp, ok := m["input"].(map[string]any); ok {
		search = inp
	}
	for _, k := range []string{"file_path", "notebook_path", "path"} {
		if v, ok := search[k].(string); ok && v != "" {
			return []string{filepath.Base(v)}
		}
	}
	return nil
}

// capText truncates s to at most n runes, appending an ellipsis when cut.
func capText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
