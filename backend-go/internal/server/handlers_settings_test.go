package server

import (
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
)

// setupSettingsServer creates a Server backed by an in-memory SQLite DB with
// the test user set as admin (so PATCH /api/settings is allowed).
func setupSettingsServer(t *testing.T) (s *Server, bearerToken string) {
	t.Helper()
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	const adminEmail = "admin@test"
	if _, err := conn.Exec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u1',?,?,'Admin')`,
		adminEmail, "local:"+adminEmail); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	sessID := "test-session-settings"
	if _, err := conn.Exec(
		`INSERT INTO sessions (id, user_id, expires_at) VALUES (?, ?, ?)`,
		sessID, "u1", "2099-01-01T00:00:00Z",
	); err != nil {
		t.Fatalf("insert session: %v", err)
	}

	cfg := &config.Config{
		DBDriver:     "sqlite",
		DashboardURL: "http://localhost",
		AdminEmail:   adminEmail, // make the test user an admin
	}
	s = New(cfg, conn)
	return s, sessID
}
