package server

import (
	"context"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/db"
)

// TestClaimSkipsHeldTask proves the auto_start gate: a todo created held
// (auto_start=0) is never claimed by the dispatcher, while flipping the flag to
// 1 (what a manual start does) makes it claimable.
func TestClaimSkipsHeldTask(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO users (id, email, oauth_sub) VALUES ('u','u@x','local:u@x')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility) VALUES ('a','u','agent','private')`)
	mustExec(`INSERT INTO tasks (id, user_id, title, status, assigned_agent_id, reviewer_id, auto_start)
		VALUES ('held','u','t','todo','a','u',0)`)

	d := newDispatcher(conn, nil, db.SQLite)
	ctx := context.Background()

	// Held task must not be claimed.
	if got, err := d.claimNextTodo(ctx, "u", "a"); err != nil {
		t.Fatalf("claim (held): %v", err)
	} else if got != nil {
		t.Fatalf("held task was claimed (%s); auto_start gate not applied", got.id)
	}

	// Starting clears the hold; now it claims.
	mustExec(`UPDATE tasks SET auto_start = 1 WHERE id = 'held'`)
	got, err := d.claimNextTodo(ctx, "u", "a")
	if err != nil {
		t.Fatalf("claim (released): %v", err)
	}
	if got == nil || got.id != "held" {
		t.Fatalf("released task not claimed, got %+v", got)
	}
	var status string
	if err := conn.QueryRow(`SELECT status FROM tasks WHERE id = 'held'`).Scan(&status); err != nil {
		t.Fatalf("scan status: %v", err)
	}
	if status != "running" {
		t.Fatalf("status = %q, want running", status)
	}
}
