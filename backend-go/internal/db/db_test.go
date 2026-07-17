package db

import (
	"database/sql"
	"os"
	"strings"
	"testing"
)

func TestOpenAppliesP1Schema(t *testing.T) {
	dir := t.TempDir()
	conn, err := OpenSQLite(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	for _, table := range []string{
		"schema_migrations", "users", "oauth_states", "sessions",
		"runtimes", "daemon_tokens", "pairing_codes",
		"agents", "tasks", "messages",
		"watchers", "app_settings", "marketplace_sources",
	} {
		var name string
		err := conn.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table,
		).Scan(&name)
		if err != nil {
			t.Fatalf("expected table %q: %v", table, err)
		}
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	conn1, err := OpenSQLite(dir)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	_ = conn1.Close()
	conn2, err := OpenSQLite(dir)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	t.Cleanup(func() { _ = conn2.Close() })
}

// TestGlobalExternalDedupIndexEnforced proves the post-016 dedup index is
// global: the same (external_source, external_key) cannot exist twice even
// under different user_ids — which is exactly the cross-user duplication the
// old per-user index allowed.
func TestGlobalExternalDedupIndexEnforced(t *testing.T) {
	dir := t.TempDir()
	conn, err := OpenSQLite(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	mustExec(t, conn, `INSERT INTO users (id, email, oauth_sub) VALUES ('uA','a@x','sa'),('uB','b@x','sb')`)
	mustExec(t, conn, `INSERT INTO tasks (id, user_id, title, external_source, external_key)
		VALUES ('t1','uA','t','jira','PROJ-1')`)

	// Same ticket, different user — rejected now (would have been allowed by the
	// per-user index).
	if _, err := conn.Exec(`INSERT INTO tasks (id, user_id, title, external_source, external_key)
		VALUES ('t2','uB','t','jira','PROJ-1')`); err == nil {
		t.Fatal("expected unique-constraint failure inserting a cross-user duplicate")
	}
	// A different ticket still inserts fine.
	mustExec(t, conn, `INSERT INTO tasks (id, user_id, title, external_source, external_key)
		VALUES ('t3','uB','t','jira','PROJ-2')`)
	// Locally authored tasks (NULL external_source) never collide.
	mustExec(t, conn, `INSERT INTO tasks (id, user_id, title) VALUES ('t4','uA','local-a'),('t5','uB','local-b')`)
}

// TestGlobalExternalDedupCollapse simulates a pre-016 DB carrying cross-user
// duplicates, runs the real 016 migration file, and asserts it collapses each
// ticket to one row — keeping the row with work (a running task) over a fresh
// re-import even when the fresh row is more recently updated.
func TestGlobalExternalDedupCollapse(t *testing.T) {
	dir := t.TempDir()
	conn, err := OpenSQLite(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// Revert to the per-user index so we can plant cross-user duplicates the way
	// the old schema allowed.
	mustExec(t, conn, `DROP INDEX idx_tasks_external`)
	mustExec(t, conn, `CREATE UNIQUE INDEX idx_tasks_external
		ON tasks(user_id, external_source, external_key) WHERE external_source IS NOT NULL`)

	mustExec(t, conn, `INSERT INTO users (id, email, oauth_sub) VALUES ('uA','a@x','sa'),('uB','b@x','sb')`)
	// PROJ-1: A is mid-run (older), B is a fresh re-import (newer). Work must win.
	mustExec(t, conn, `INSERT INTO tasks (id, user_id, title, status, external_source, external_key, updated_at)
		VALUES ('keep','uA','t','running','jira','PROJ-1','2024-01-01T00:00:00Z')`)
	mustExec(t, conn, `INSERT INTO tasks (id, user_id, title, status, external_source, external_key, updated_at)
		VALUES ('drop','uB','t','todo','jira','PROJ-1','2024-06-01T00:00:00Z')`)
	// PROJ-2: single row, must survive untouched.
	mustExec(t, conn, `INSERT INTO tasks (id, user_id, title, status, external_source, external_key, updated_at)
		VALUES ('solo','uA','t','todo','jira','PROJ-2','2024-01-01T00:00:00Z')`)

	sqlBytes, err := os.ReadFile("migrations/sqlite/016_global_external_dedup.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	mustExec(t, conn, string(sqlBytes))

	survivors := map[string]string{} // external_key -> surviving id
	rows, err := conn.Query(`SELECT external_key, id FROM tasks WHERE external_source = 'jira'`)
	if err != nil {
		t.Fatalf("query survivors: %v", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if prev, dup := survivors[key]; dup {
			t.Fatalf("ticket %s still duplicated: %s and %s", key, prev, id)
		}
		survivors[key] = id
	}
	if survivors["PROJ-1"] != "keep" {
		t.Errorf("PROJ-1 should keep the running row 'keep', got %q", survivors["PROJ-1"])
	}
	if survivors["PROJ-2"] != "solo" {
		t.Errorf("PROJ-2 should be untouched ('solo'), got %q", survivors["PROJ-2"])
	}
}

func mustExec(t *testing.T, conn *sql.DB, q string) {
	t.Helper()
	if _, err := conn.Exec(q); err != nil {
		t.Fatalf("exec %q: %v", strings.SplitN(q, "\n", 2)[0], err)
	}
}

// TestRenameWatcherCursorRepair simulates a DB bootstrapped before the
// watchers.cursor → last_cursor rename and proves the next Open repairs
// it. (The rename edited 001_init.sql in place, so pre-rename DBs never
// pick it up through migrations.)
func TestRenameWatcherCursorRepair(t *testing.T) {
	dir := t.TempDir()
	conn, err := OpenSQLite(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Flip the column back to its pre-rename name to fake an old DB.
	if _, err := conn.Exec("ALTER TABLE watchers RENAME COLUMN last_cursor TO `cursor`"); err != nil {
		t.Fatalf("simulate old schema: %v", err)
	}
	_ = conn.Close()

	conn, err = OpenSQLite(dir)
	if err != nil {
		t.Fatalf("re-Open (repair): %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	var n int
	if err := conn.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('watchers') WHERE name = 'last_cursor'`,
	).Scan(&n); err != nil {
		t.Fatalf("probe last_cursor: %v", err)
	}
	if n != 1 {
		t.Fatalf("watchers.last_cursor missing after repair")
	}
}
