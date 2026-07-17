package daemonws

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// TestIngestConversationEvent covers the chat-mode ingest path: an agent text
// event is persisted with the authoring agent attributed from the triggering
// user message, and a done event upserts the (conversation, agent) session id
// and accumulates usage onto the conversation.
func TestIngestConversationEvent(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hub := New(conn, auth.New(&config.Config{}, conn), db.SQLite)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u1','a@x','local:a@x','A')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility) VALUES ('ag1','u1','backend','private')`)
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c1','u1','t','/ws')`)
	msgID := uuid.NewString()
	mustExec(`INSERT INTO conversation_messages (id, conversation_id, role, kind, content, target_agent_id)
		VALUES (?, 'c1','user','text','hi','ag1')`, msgID)

	ctx := context.Background()

	// Agent text event → persisted agent row attributed to ag1 (daemon stamps
	// the authoring agent on the event).
	hub.ingestConversationEvent(ctx, "u1", protocol.TaskEvent{
		ConversationID: "c1", MessageID: msgID, AgentID: "ag1", Kind: protocol.TaskEventText, Content: "working",
	})
	var role, author, content string
	if err := conn.QueryRow(
		`SELECT role, author_agent_id, content FROM conversation_messages
		 WHERE conversation_id='c1' AND role='agent'`,
	).Scan(&role, &author, &content); err != nil {
		t.Fatalf("scan agent row: %v", err)
	}
	if author != "ag1" || content != "working" {
		t.Fatalf("agent row author/content = %q/%q, want ag1/working", author, content)
	}

	// Done event with session_id + usage → session upsert + conversation totals.
	meta, _ := json.Marshal(map[string]any{
		"session_id": "sess-xyz", "input_tokens": 10, "output_tokens": 5, "cost_usd": 0.25,
	})
	hub.ingestConversationEvent(ctx, "u1", protocol.TaskEvent{
		ConversationID: "c1", MessageID: msgID, AgentID: "ag1", Kind: protocol.TaskEventDone, Status: "review", Meta: meta,
	})

	var sid string
	if err := conn.QueryRow(
		`SELECT session_id FROM conversation_agent_sessions WHERE conversation_id='c1' AND agent_id='ag1'`,
	).Scan(&sid); err != nil {
		t.Fatalf("scan session: %v", err)
	}
	if sid != "sess-xyz" {
		t.Fatalf("session_id = %q, want sess-xyz", sid)
	}

	var in, out int64
	var cost float64
	if err := conn.QueryRow(
		`SELECT input_tokens, output_tokens, cost_usd FROM conversations WHERE id='c1'`,
	).Scan(&in, &out, &cost); err != nil {
		t.Fatalf("scan conversation totals: %v", err)
	}
	if in != 10 || out != 5 || cost != 0.25 {
		t.Fatalf("totals = %d/%d/%v, want 10/5/0.25", in, out, cost)
	}

	// A second turn's done event must UPDATE the same session row, not insert a
	// duplicate (composite PK), and add to the running totals.
	meta2, _ := json.Marshal(map[string]any{"session_id": "sess-2", "input_tokens": 3})
	hub.ingestConversationEvent(ctx, "u1", protocol.TaskEvent{
		ConversationID: "c1", MessageID: msgID, AgentID: "ag1", Kind: protocol.TaskEventDone, Status: "review", Meta: meta2,
	})
	var n int
	if err := conn.QueryRow(
		`SELECT COUNT(*) FROM conversation_agent_sessions WHERE conversation_id='c1' AND agent_id='ag1'`,
	).Scan(&n); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if n != 1 {
		t.Fatalf("session rows = %d, want 1 (upsert)", n)
	}
	if err := conn.QueryRow(`SELECT session_id, input_tokens FROM conversations c
		JOIN conversation_agent_sessions s ON s.conversation_id=c.id
		WHERE c.id='c1'`).Scan(&sid, &in); err != nil {
		t.Fatalf("scan after second turn: %v", err)
	}
	if sid != "sess-2" || in != 13 {
		t.Fatalf("after 2nd turn session/in = %q/%d, want sess-2/13", sid, in)
	}
}

// TestIngestConversationEventDoneBeforeIdle pins the frame order the sidebar
// spinner depends on: the terminal callback (advanceConversation on the server,
// which broadcasts the batch-level "idle" note) must fire AFTER the `done`
// frame is forwarded. The client treats any non-idle conversation event as
// "running", so an idle→done order re-lights the spinner with nothing left to
// clear it.
func TestIngestConversationEventDoneBeforeIdle(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hub := New(conn, auth.New(&config.Config{}, conn), db.SQLite)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u1','a@x','local:a@x','A')`)
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c1','u1','t','/ws')`)

	// Fake dashboard connection: every BroadcastToUser frame lands in order on
	// the buffered send channel.
	dc := &dashboardConn{userID: "u1", send: make(chan []byte, 16)}
	hub.mu.Lock()
	hub.dashByUser["u1"] = map[*dashboardConn]struct{}{dc: {}}
	hub.mu.Unlock()

	// Mimic the server wiring: the last turn's terminal callback drains the
	// batch and broadcasts "idle".
	hub.SetOnConversationTerminal(func(userID, conversationID, _ string) {
		hub.EmitConversationNote(userID, conversationID, "idle", "")
	})

	hub.ingestConversationEvent(context.Background(), "u1", protocol.TaskEvent{
		ConversationID: "c1", Kind: protocol.TaskEventDone,
	})

	var kinds []string
	for len(dc.send) > 0 {
		var ev struct {
			Type    string             `json:"type"`
			Payload protocol.TaskEvent `json:"payload"`
		}
		if err := json.Unmarshal(<-dc.send, &ev); err != nil {
			t.Fatalf("decode frame: %v", err)
		}
		if ev.Type == protocol.TypeTaskEvent {
			kinds = append(kinds, ev.Payload.Kind)
		}
	}
	if len(kinds) != 2 || kinds[0] != protocol.TaskEventDone || kinds[1] != "idle" {
		t.Fatalf("task_event kinds = %v, want [done idle]", kinds)
	}
}
