package daemonws

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// SetOnConversationTerminal registers the callback fired after a conversation
// turn reaches a terminal state (`done` frame), so the server can clear its
// per-conversation in-flight guard and let the next message dispatch. nil-safe.
func (h *Hub) SetOnConversationTerminal(fn func(userID, conversationID, turnID string)) {
	h.onConversationTerminal = fn
}

// conversationAgentForMessage returns the agent that owns a turn, i.e. the
// ingestConversationEvent is the chat-mode twin of ingestTaskEvent: it
// persists durable transcript rows into conversation_messages, folds a turn's
// usage/session into the conversation on `done`, and fans every event out to
// the owning user's dashboards. Routed here (instead of ingestTaskEvent) when
// a TaskEvent carries a ConversationID.
func (h *Hub) ingestConversationEvent(ctx context.Context, userID string, ev protocol.TaskEvent) {
	// Ownership guard: the daemon reporting events (userID = runtime owner)
	// must own the conversation. Desktop is single-user, but keep the check so
	// the same code is safe on the multi-user server.
	var owner string
	if err := h.db.QueryRowContext(ctx,
		`SELECT user_id FROM conversations WHERE id = ?`, ev.ConversationID).Scan(&owner); err != nil || owner != userID {
		return
	}

	switch ev.Kind {
	case protocol.TaskEventStatus:
		// session_id / usage flow through to dashboards but aren't persisted
		// here; chat has no per-task workspace path to record.
	case protocol.TaskEventText, protocol.TaskEventToolUse,
		protocol.TaskEventToolResult, protocol.TaskEventError:
		role := "agent"
		if ev.Kind == protocol.TaskEventError {
			role = "system"
		}
		var meta sql.NullString
		if len(ev.Meta) > 0 {
			meta = sql.NullString{String: string(ev.Meta), Valid: true}
		}
		name := sql.NullString{String: ev.Name, Valid: ev.Name != ""}
		// Author = the agent that ran this turn (daemon-stamped). Empty for the
		// raw/default agent → NULL author (no agents row to reference).
		author := sql.NullString{String: ev.AgentID, Valid: ev.AgentID != ""}
		// Turn id groups this row with its turn's siblings so the transcript
		// renderer can split back-to-back turns of the same agent.
		turnID := sql.NullString{String: ev.TurnID, Valid: ev.TurnID != ""}
		_, _ = h.db.ExecContext(ctx, `
			INSERT INTO conversation_messages (id, conversation_id, role, kind, content, meta, name, author_agent_id, turn_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			uuid.NewString(), ev.ConversationID, role, ev.Kind, ev.Content, meta, name, author, turnID)
	case protocol.TaskEventDone:
		// Persist the resumable session. A named agent's session is keyed per
		// (conversation, agent); the raw/default agent (empty AgentID) has no
		// agents row, so its session lives on the conversation.
		if sid := extractSessionID(ev.Meta); sid != "" {
			if ev.AgentID != "" {
				_, _ = h.db.ExecContext(ctx, h.upsertConversationSessionSQL(),
					ev.ConversationID, ev.AgentID, sid, db.NowISO())
			} else {
				_, _ = h.db.ExecContext(ctx,
					`UPDATE conversations SET raw_session_id=? WHERE id=?`, sid, ev.ConversationID)
			}
		}
		// Accumulate this turn's usage/cost/duration onto the conversation.
		dur := extractDurationMs(ev.Meta)
		u := extractUsage(ev.Meta)
		now := db.NowISO()
		_, _ = h.db.ExecContext(ctx, `
			UPDATE conversations
			SET last_active_at=?,
			    run_duration_ms=run_duration_ms + ?,
			    input_tokens=input_tokens + ?,
			    output_tokens=output_tokens + ?,
			    cache_creation_input_tokens=cache_creation_input_tokens + ?,
			    cache_read_input_tokens=cache_read_input_tokens + ?,
			    cost_usd=cost_usd + ?
			WHERE id=?`, now, dur,
			u.inputTokens, u.outputTokens, u.cacheCreationInputTokens,
			u.cacheReadInputTokens, u.costUSD, ev.ConversationID)
		h.BroadcastConversationUpdate(userID, ev.ConversationID)
	}

	// Forward every event (including thinking/status) to dashboards.
	if msg, err := protocol.Encode(protocol.TypeTaskEvent, ev); err == nil {
		h.BroadcastToUser(userID, msg)
	}

	// Fire the terminal callback AFTER the `done` frame is forwarded: the
	// callback (advanceConversation) may broadcast the batch-level "idle" note,
	// and "idle" must be the LAST frame the client sees — a `done` landing
	// after it re-lights the sidebar spinner with nothing left to clear it.
	// Session persistence above stays before the callback, so the next stage's
	// dispatch reads the fresh resume session id.
	if ev.Kind == protocol.TaskEventDone && h.onConversationTerminal != nil {
		h.onConversationTerminal(userID, ev.ConversationID, ev.TurnID)
	}
}

// upsertConversationSessionSQL is the per-dialect UPSERT for the
// (conversation_id, agent_id) → session_id map.
func (h *Hub) upsertConversationSessionSQL() string {
	if h.dialect == db.MySQL {
		return `INSERT INTO conversation_agent_sessions (conversation_id, agent_id, session_id, updated_at)
		        VALUES (?, ?, ?, ?)
		        ON DUPLICATE KEY UPDATE session_id=VALUES(session_id), updated_at=VALUES(updated_at)`
	}
	return `INSERT INTO conversation_agent_sessions (conversation_id, agent_id, session_id, updated_at)
	        VALUES (?, ?, ?, ?)
	        ON CONFLICT(conversation_id, agent_id) DO UPDATE SET session_id=excluded.session_id, updated_at=excluded.updated_at`
}

// EmitConversationError pushes a live error + terminal `done` to the owner's
// dashboards for a conversation, WITHOUT going through ingest (so it fires no
// terminal callback / batch advance). Used by the server when a turn can't be
// dispatched at all (runtime offline, planning failed) — the UI shows the error
// and stops the spinner. Not persisted; it's a transient dispatch failure.
func (h *Hub) EmitConversationError(userID, conversationID, msg string) {
	for _, ev := range []protocol.TaskEvent{
		{ConversationID: conversationID, Kind: protocol.TaskEventError, Content: msg},
		// "idle" tells the UI the batch is over (stop the spinner). Not a
		// per-turn `done` — this is a batch-level dispatch failure.
		{ConversationID: conversationID, Kind: "idle"},
	} {
		if b, err := protocol.Encode(protocol.TypeTaskEvent, ev); err == nil {
			h.BroadcastToUser(userID, b)
		}
	}
}

// EmitConversationNote pushes a live, non-persisted conversation event of an
// arbitrary kind (e.g. "plan") to the owner's dashboards, so transient notes
// show immediately without waiting for a refetch. Not ingested → no DB write,
// no terminal callback.
func (h *Hub) EmitConversationNote(userID, conversationID, kind, content string) {
	ev := protocol.TaskEvent{ConversationID: conversationID, Kind: kind, Content: content}
	if b, err := protocol.Encode(protocol.TypeTaskEvent, ev); err == nil {
		h.BroadcastToUser(userID, b)
	}
}

// BroadcastConversationDelete tells the owner's dashboards to drop a
// conversation row (sent after it's deleted from the DB).
func (h *Hub) BroadcastConversationDelete(userID, conversationID string) {
	if b, err := protocol.Encode("conversation_delete", map[string]string{"id": conversationID}); err == nil {
		h.BroadcastToUser(userID, b)
	}
}

// BroadcastConversationUpdate loads the conversation row and pushes a
// conversation_update frame to the owner's dashboards.
func (h *Hub) BroadcastConversationUpdate(userID, conversationID string) {
	row, ok := h.loadConversationRow(conversationID)
	if !ok {
		return
	}
	if msg, err := protocol.Encode("conversation_update", row); err == nil {
		h.BroadcastToUser(userID, msg)
	}
}

func (h *Hub) loadConversationRow(conversationID string) (map[string]any, bool) {
	var (
		id, workspacePath, createdAt, lastActiveAt string
		title, archivedAt, targetIDs               sql.NullString
		inTok, outTok, cacheCreate, cacheRead, dur int64
		costUSD                                    float64
	)
	err := h.db.QueryRow(
		`
		SELECT id, title, workspace_path, created_at, last_active_at, archived_at,
		       input_tokens, output_tokens, cache_creation_input_tokens,
		       cache_read_input_tokens, cost_usd, run_duration_ms, target_agent_ids
		FROM conversations WHERE id = ?`, conversationID,
	).Scan(&id, &title, &workspacePath, &createdAt, &lastActiveAt, &archivedAt,
		&inTok, &outTok, &cacheCreate, &cacheRead, &costUSD, &dur, &targetIDs)
	if err != nil {
		return nil, false
	}
	return map[string]any{
		"id": id, "title": title.String, "workspace_path": workspacePath,
		"created_at": createdAt, "last_active_at": lastActiveAt,
		"archived_at":  archivedAt.String,
		"input_tokens": inTok, "output_tokens": outTok,
		"cache_creation_input_tokens": cacheCreate,
		"cache_read_input_tokens":     cacheRead,
		"cost_usd":                    costUSD, "run_duration_ms": dur,
		"target_agent_ids": parseIDList(targetIDs.String),
	}, true
}

// parseIDList decodes the stored JSON id array; nil-safe on empty/garbage so a
// bad row degrades to "no sticky target" instead of a dropped frame.
func parseIDList(s string) []string {
	if s == "" {
		return nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(s), &ids); err != nil {
		return nil
	}
	return ids
}
