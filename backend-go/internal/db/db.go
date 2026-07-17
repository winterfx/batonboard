// Package db owns the schema and migrations for the batonboard server. It
// supports two engines selected at Open time: SQLite (default, local dev) and
// MySQL (int/prod). Dialect-specific DDL lives under migrations/<dialect>/.
package db

import (
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-sql-driver/mysql"
	_ "modernc.org/sqlite"

	"github.com/winterfx/batonboard/backend-go/internal/config"
)

//go:embed migrations
var migrationsFS embed.FS

// rdsCABundle is the Amazon RDS global CA bundle, embedded so TLS connections
// to a managed RDS instance can verify the server cert without shipping a
// separate file.
//
//go:embed rds_aws_cert/global-bundle.pem
var rdsCABundle []byte

// ErrNotFound is returned by helpers that look up a single row when nothing matches.
var ErrNotFound = errors.New("not found")

// Open connects to the configured engine and applies the matching migration
// set. The first migration file (alphabetically) runs unconditionally as the
// bootstrap — it must be idempotent because every startup re-executes it.
// Subsequent migrations are recorded in schema_migrations and skipped once
// applied.
func Open(cfg *config.Config) (*sql.DB, error) {
	switch cfg.DBDriver {
	case string(MySQL):
		return openMySQL(cfg)
	default:
		return OpenSQLite(cfg.DataDir)
	}
}

// OpenSQLite opens (and migrates) a SQLite database at dataDir/server.db. It's
// the default engine and is also handy for tests that just need a real DB
// without assembling a full *config.Config.
func OpenSQLite(dataDir string) (*sql.DB, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir data dir: %w", err)
	}
	dbPath := filepath.Join(dataDir, "server.db")

	conn, err := sql.Open("sqlite", dbPath+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	for _, p := range []string{
		`PRAGMA journal_mode = WAL`,
		`PRAGMA synchronous = NORMAL`,
	} {
		if _, err := conn.Exec(p); err != nil {
			slog.Warn("pragma failed", "pragma", p, "err", err)
		}
	}

	if err := applyMigrations(conn, SQLite); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func openMySQL(cfg *config.Config) (*sql.DB, error) {
	if cfg.DBHost == "" || cfg.DBUser == "" {
		return nil, fmt.Errorf("mysql: DB_SERVICE_HOST and DB_SERVICE_USER are required when DB_DRIVER=mysql")
	}
	if cfg.DBSSL {
		if err := registerMySQLTLS(cfg); err != nil {
			return nil, err
		}
	}
	if err := createMySQLDatabase(cfg); err != nil {
		return nil, err
	}
	conn, err := sql.Open("mysql", cfg.MySQLDSN())
	if err != nil {
		return nil, fmt.Errorf("open mysql: %w", err)
	}
	// Bound the pool so we don't exhaust RDS max_connections; a lifetime cap
	// also lets RDS recycle/rebalance connections.
	conn.SetMaxOpenConns(cfg.DBMaxOpenConns)
	conn.SetMaxIdleConns(cfg.DBMaxIdleConns)
	conn.SetConnMaxLifetime(cfg.DBConnMaxLifetime)
	conn.SetConnMaxIdleTime(cfg.DBConnMaxIdleTime)
	if err := conn.Ping(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ping mysql %s:%s/%s: %w", cfg.DBHost, cfg.DBPort, cfg.DBName, err)
	}
	if err := applyMigrations(conn, MySQL); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// createMySQLDatabase connects to the server with no schema selected and
// creates the target database if it's missing, so a fresh RDS instance only
// needs a reachable account with CREATE privilege — no manual DDL.
func createMySQLDatabase(cfg *config.Config) error {
	if err := validateDBName(cfg.DBName); err != nil {
		return err
	}
	srv, err := sql.Open("mysql", cfg.MySQLServerDSN())
	if err != nil {
		return fmt.Errorf("open mysql server: %w", err)
	}
	defer func() { _ = srv.Close() }()

	// DBName is validated above; backtick-quote so it's a real identifier.
	stmt := fmt.Sprintf(
		"CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci",
		cfg.DBName,
	)
	if _, err := srv.Exec(stmt); err != nil {
		return fmt.Errorf("create database %q: %w", cfg.DBName, err)
	}
	return nil
}

// validateDBName guards the database name before it's interpolated into a
// CREATE DATABASE statement (identifiers can't be bound as ? params). Allows
// only letters, digits, and underscore.
func validateDBName(name string) error {
	if name == "" {
		return fmt.Errorf("mysql: DB_SERVICE_NAME is empty")
	}
	for _, r := range name {
		if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			continue
		}
		return fmt.Errorf("mysql: invalid DB_SERVICE_NAME %q (allowed: letters, digits, underscore)", name)
	}
	return nil
}

// registerMySQLTLS registers a TLS config (under config.MySQLTLSConfigName) that
// the DSN's tls=... param selects. RootCAs is the embedded Amazon RDS bundle so
// the managed RDS server cert verifies without a system trust store entry.
// DBSSLVerify=false keeps the connection encrypted but skips verification
// (InsecureSkipVerify).
func registerMySQLTLS(cfg *config.Config) error {
	tlsCfg := &tls.Config{ServerName: cfg.DBHost}
	if cfg.DBSSLVerify {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(rdsCABundle) {
			return fmt.Errorf("mysql tls: failed to parse embedded RDS CA bundle")
		}
		tlsCfg.RootCAs = pool
	} else {
		tlsCfg.InsecureSkipVerify = true
	}
	if err := mysql.RegisterTLSConfig(config.MySQLTLSConfigName, tlsCfg); err != nil {
		return fmt.Errorf("mysql tls: register config: %w", err)
	}
	return nil
}

func applyMigrations(conn *sql.DB, dialect Dialect) error {
	files, err := loadMigrationFiles(dialect)
	if err != nil {
		return fmt.Errorf("load migrations: %w", err)
	}
	if len(files) == 0 {
		return fmt.Errorf("no migration files found")
	}

	// Bootstrap the tracking table using the first migration.
	if _, err := conn.Exec(files[0].stmt); err != nil {
		return fmt.Errorf("bootstrap schema_migrations: %w", err)
	}

	applied, err := loadApplied(conn)
	if err != nil {
		return err
	}

	for _, m := range files[1:] {
		if applied[m.id] {
			continue
		}
		tx, err := conn.Begin()
		if err != nil {
			return fmt.Errorf("begin tx %s: %w", m.id, err)
		}
		if _, err := tx.Exec(m.stmt); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %s: %w", m.id, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(id) VALUES (?)`, m.id); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %s: %w", m.id, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit %s: %w", m.id, err)
		}
		slog.Info("migration applied", "id", m.id)
	}
	return renameWatcherCursor(conn, dialect)
}

// renameWatcherCursor repairs databases bootstrapped before the
// watchers.cursor → last_cursor rename. That rename edited 001_init.sql in
// place (it's the idempotent bootstrap, CREATE TABLE IF NOT EXISTS), so a DB
// created before it keeps the old column forever. Both shapes exist in the
// wild — pre-rename DBs have `cursor`, post-rename bootstraps already have
// `last_cursor` — so this must probe before renaming; a blind RENAME in a
// numbered migration would fail on one of the two.
func renameWatcherCursor(conn *sql.DB, dialect Dialect) error {
	var probe string
	if dialect == MySQL {
		probe = `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = DATABASE() AND table_name = 'watchers' AND column_name = 'cursor'`
	} else {
		probe = `SELECT COUNT(*) FROM pragma_table_info('watchers') WHERE name = 'cursor'`
	}
	var n int
	if err := conn.QueryRow(probe).Scan(&n); err != nil {
		return fmt.Errorf("probe watchers.cursor: %w", err)
	}
	if n == 0 {
		return nil
	}
	// `cursor` is a reserved word in MySQL; backticks are also valid SQLite
	// quoting under modernc, so one statement serves both dialects.
	if _, err := conn.Exec("ALTER TABLE watchers RENAME COLUMN `cursor` TO last_cursor"); err != nil {
		return fmt.Errorf("rename watchers.cursor: %w", err)
	}
	slog.Info("migration applied", "id", "repair_rename_watchers_cursor")
	return nil
}

type migration struct {
	id   string
	stmt string
}

func loadMigrationFiles(dialect Dialect) ([]migration, error) {
	dir := "migrations/" + string(dialect)
	entries, err := migrationsFS.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	out := make([]migration, 0, len(names))
	for _, name := range names {
		data, err := migrationsFS.ReadFile(dir + "/" + name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		id := strings.TrimSuffix(name, ".sql")
		out = append(out, migration{id: id, stmt: string(data)})
	}
	return out, nil
}

func loadApplied(conn *sql.DB) (map[string]bool, error) {
	rows, err := conn.Query(`SELECT id FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("load applied: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan applied: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}
