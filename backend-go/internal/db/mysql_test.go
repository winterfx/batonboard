package db

import (
	"os"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
)

// TestMySQLMigrations exercises the MySQL DDL against a real server. It's
// skipped unless the DB_SERVICE_* env vars point at a throwaway MySQL 8
// instance, e.g. (the database is auto-created by Open, no MYSQL_DATABASE needed):
//
//	docker run --rm -d -p 3306:3306 -e MYSQL_ROOT_PASSWORD=pw mysql:8
//	DB_SERVICE_HOST=127.0.0.1 DB_SERVICE_USER=root DB_SERVICE_PASSWORD=pw \
//	  go test ./internal/db -run TestMySQLMigrations -count=1 -v
//
// It applies the schema twice to prove the bootstrap file is idempotent on
// MySQL (no CREATE INDEX IF NOT EXISTS), then checks every table exists.
func TestMySQLMigrations(t *testing.T) {
	host := os.Getenv("DB_SERVICE_HOST")
	if host == "" {
		t.Skip("set DB_SERVICE_HOST/USER/PASSWORD to run the MySQL migration test")
	}
	cfg := &config.Config{
		DBDriver:   string(MySQL),
		DBHost:     host,
		DBPort:     getenvOr("DB_SERVICE_PORT", "3306"),
		DBUser:     os.Getenv("DB_SERVICE_USER"),
		DBPassword: os.Getenv("DB_SERVICE_PASSWORD"),
		DBName:     getenvOr("DB_SERVICE_NAME", "batonboard"),
	}

	conn, err := Open(cfg)
	if err != nil {
		t.Fatalf("first Open (migrate): %v", err)
	}
	_ = conn.Close()

	// Re-open: the bootstrap migration re-runs and must be a no-op.
	conn, err = Open(cfg)
	if err != nil {
		t.Fatalf("second Open (idempotent re-migrate): %v", err)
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
			`SELECT table_name FROM information_schema.tables
			 WHERE table_schema = DATABASE() AND table_name = ?`, table,
		).Scan(&name)
		if err != nil {
			t.Fatalf("expected table %q: %v", table, err)
		}
	}

	// sandbox (002) and password_hash (003) must have been applied.
	for _, col := range []struct{ table, column string }{
		{"agents", "sandbox"},
		{"users", "password_hash"},
	} {
		var name string
		err := conn.QueryRow(
			`SELECT column_name FROM information_schema.columns
			 WHERE table_schema = DATABASE() AND table_name = ? AND column_name = ?`,
			col.table, col.column,
		).Scan(&name)
		if err != nil {
			t.Fatalf("expected column %s.%s: %v", col.table, col.column, err)
		}
	}
}

func getenvOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
