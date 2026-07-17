package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// TestAdvanceConversationEmitsIdleAfterAbort is the regression test for "Stop
// doesn't stop": cancelling a conversation aborts its batch BEFORE the killed
// turn's terminal `done` frame arrives, so advanceConversation used to find no
// batch and return without ever emitting the batch-level `idle` — while the
// events the dying process streamed after the click had already re-lit the
// client's spinner. The settling turn of an aborted batch must emit `idle`.
func TestAdvanceConversationEmitsIdleAfterAbort(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s := New(&config.Config{DBDriver: "sqlite", DashboardURL: "http://localhost"}, conn)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u1','a@x','local:a@x','A')`)
	sess := uuid.NewString()
	mustExec(`INSERT INTO sessions (id, user_id, expires_at) VALUES (?, 'u1', ?)`,
		sess, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c1','u1','t','/ws')`)

	// A live dashboard connection to observe the broadcast.
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/dashboard", s.hub.HandleDashboard)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dash, resp, err := websocket.Dial(ctx, strings.Replace(ts.URL, "http://", "ws://", 1)+"/ws/dashboard",
		&websocket.DialOptions{HTTPHeader: http.Header{"Cookie": []string{"ot_session=" + sess}}})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial dashboard: %v", err)
	}
	t.Cleanup(func() { _ = dash.Close(websocket.StatusNormalClosure, "") })

	// Reserve a batch then abort it (what handleCancelConversation does), and
	// only then let the killed turn's terminal frame advance the conversation.
	if !s.convOrch.reserve("c1", "u1", "/ws", "m1") {
		t.Fatal("reserve failed")
	}
	s.convOrch.abort("c1")
	s.advanceConversation("c1", "turn-1")

	// The dashboard must receive the batch-level idle for c1.
	deadline := time.Now().Add(3 * time.Second)
	for {
		rctx, rcancel := context.WithDeadline(context.Background(), deadline)
		_, data, err := dash.Read(rctx)
		rcancel()
		if err != nil {
			t.Fatalf("no idle frame after aborted-batch turn settled: %v", err)
		}
		f, err := protocol.Decode(data)
		if err != nil || f.Type != protocol.TypeTaskEvent {
			continue
		}
		var ev protocol.TaskEvent
		if err := f.DecodePayload(&ev); err != nil {
			continue
		}
		if ev.ConversationID == "c1" && ev.Kind == "idle" {
			return // regression covered
		}
	}
}
