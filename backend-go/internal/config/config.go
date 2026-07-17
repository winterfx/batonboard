// Package config loads server runtime config from environment variables
// (with optional .env file).
package config

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config holds runtime configuration for the batonboard server.
type Config struct {
	Port int
	Host string

	DataDir     string
	FrontendDir string

	// DBDriver selects the persistence engine: "sqlite" (default, local dev)
	// or "mysql" (team/prod deploys). The MySQL connection is built from the
	// DB_SERVICE_* vars below so a deploy's values file maps straight onto
	// env. SQLite keeps using DataDir.
	DBDriver   string
	DBHost     string
	DBPort     string
	DBUser     string
	DBPassword string
	DBName     string

	// DBSSL turns on a TLS connection to MySQL (managed RDS usually has
	// require_secure_transport=ON). DBSSLVerify controls whether the server
	// certificate is verified against the bundled Amazon RDS CA. The CA
	// bundle is embedded in the db package; no external cert file is needed.
	DBSSL       bool
	DBSSLVerify bool

	// Connection pool limits for the MySQL *sql.DB. database/sql defaults are
	// unbounded MaxOpenConns + only 2 idle, which can exhaust RDS
	// max_connections under load — so we cap them (max 20 open). All
	// overridable via env.
	DBMaxOpenConns    int
	DBMaxIdleConns    int
	DBConnMaxLifetime time.Duration
	DBConnMaxIdleTime time.Duration

	// ArchiveDir is where the server caches the Claude session JSONL it
	// pulls from the daemon at task-archive time, so the tracecc report
	// can be re-rendered later without the daemon being online. Defaults
	// to <DataDir>/archives.
	ArchiveDir string

	// ServerURL is the public base URL where this server is reachable
	// (e.g. https://batonboard.example.com). Reported to daemons during
	// pairing and used to build absolute links.
	ServerURL string

	// DashboardURL is where the SPA lives. Defaults to ServerURL. In dev
	// the SPA runs on Vite (e.g. http://localhost:5173) while the server
	// listens on 8787, so the two diverge.
	DashboardURL string

	// BasePath is the URL path prefix the whole app is served under, e.g.
	// "/kanban" when fronted by a shared host that path-routes to several
	// services. Empty (default) = served at root. Normalized to a leading
	// slash and no trailing slash. The SPA must be built with a matching vite
	// `base` (VITE_BASE_PATH), and SERVER_URL/DASHBOARD_URL must include it.
	BasePath string

	// CookieSecure controls the Secure flag on the session cookie. Off in
	// dev (HTTP localhost), on in prod.
	CookieSecure bool

	// DevAuthBypassEmail, when non-empty, enables GET /dev/login. Hitting
	// that endpoint upserts a user with the given email and signs the
	// browser in without Google OAuth. Used only for local development —
	// the endpoint is not registered when this is empty so prod has zero
	// surface area exposed.
	DevAuthBypassEmail string

	// ChatEnabled opens chat mode (multi-agent conversations) on the team
	// server. The single-user desktop/local build always has chat on
	// regardless of this flag; team deployments opt in via CHAT_ENABLED.
	ChatEnabled bool

	// AdminEmail is the account treated as the team admin (the only one
	// allowed to edit team-wide settings and watchers). Defaults to the
	// hardcoded bootstrap admin; the desktop single-user build overrides it
	// (via ADMIN_EMAIL) to its own local user so that user can edit
	// everything — there is no separate admin in a single-user app.
	AdminEmail string

	// Jira Cloud credentials for POST /api/tasks/import. All three must be
	// set or the endpoint returns 400 "jira credentials not configured".
	// BaseURL is the site root (https://yourorg.atlassian.net).
	JiraBaseURL  string
	JiraEmail    string
	JiraAPIToken string

	// EncryptionKey is a base64-encoded 32-byte key (AES-256) used to encrypt
	// per-user API tokens before they're stored in the DB. When empty,
	// per-user credential storage is disabled and watchers fall back to the
	// global ATLASSIAN_*/GITHUB_TOKEN env creds only. Generate one with:
	//   head -c 32 /dev/urandom | base64
	EncryptionKey string

	// DaemonDistDir holds the cross-compiled daemon binaries the server hands
	// out via /install.sh + /dl/daemon/{os}/{arch}. Files are named
	// batonboard-daemon-<os>-<arch>. Set by the Docker image; empty disables
	// the download endpoints (the install script still renders but warns).
	DaemonDistDir string

	// LatestDaemonVersion is the version of the daemon binaries this server
	// serves, read once at startup from "<DaemonDistDir>/VERSION" (written by
	// scripts/release.sh). It is the baseline the daemon-update check compares
	// connected daemons against — decoupled from the server's own version, so a
	// server release no longer falsely flags up-to-date daemons. Empty when no
	// dist dir is configured or the manifest is absent, which disables the check.
	LatestDaemonVersion string

	// DefaultMarketplaces lists the hosted default plugin marketplaces seeded
	// into every user's sidebar with no clone at runtime. Each repo's content
	// is baked into the image at build time (BakedPath points at it); the
	// server reads its manifest from there directly — useful when the pod's
	// network can't clone the repo. URL is the canonical git_url stored on the
	// seeded row — daemons (whose network can reach it) still clone from it at
	// plugin-install time. An entry is seeded only when both fields are set and
	// its baked path holds a readable manifest. Populated from the index-aligned
	// comma-separated DEFAULT_MARKETPLACE_URL / DEFAULT_MARKETPLACE_BAKED_PATH.
	DefaultMarketplaces []DefaultMarketplace
}

// DefaultMarketplace is one baked-in default plugin marketplace. See
// Config.DefaultMarketplaces.
type DefaultMarketplace struct {
	URL       string
	BakedPath string
}

// BakedMarketplaceFor returns the baked content path for gitURL if it's a
// configured default marketplace, else ("", false). Used both to gate the
// "sync re-reads the baked path instead of cloning" branch and to resolve
// which baked dir a given source maps to.
func (c *Config) BakedMarketplaceFor(gitURL string) (string, bool) {
	gitURL = strings.TrimSpace(gitURL)
	if gitURL == "" {
		return "", false
	}
	for _, m := range c.DefaultMarketplaces {
		if m.URL == gitURL {
			return m.BakedPath, true
		}
	}
	return "", false
}

// parseDefaultMarketplaces zips the comma-separated URL and baked-path lists
// by index. An entry is kept only when both its URL and path are non-empty, so
// a trailing or mismatched value is dropped rather than producing a half
// configured marketplace.
func parseDefaultMarketplaces(urls, paths string) []DefaultMarketplace {
	us := splitTrimComma(urls)
	ps := splitTrimComma(paths)
	var out []DefaultMarketplace
	for i, u := range us {
		p := ""
		if i < len(ps) {
			p = ps[i]
		}
		if u == "" || p == "" {
			continue
		}
		out = append(out, DefaultMarketplace{URL: u, BakedPath: p})
	}
	return out
}

// splitTrimComma splits on commas and trims each element, preserving empties
// so index alignment between two parallel lists is kept.
func splitTrimComma(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// Load reads env vars (after loading any .env file in cwd) and returns a
// Config. Errors loading .env are non-fatal — env-only setups are common in
// containers.
func Load() (*Config, error) {
	_ = godotenv.Load()

	port, err := strconv.Atoi(getenv("PORT", "8787"))
	if err != nil {
		port = 8787
	}

	// Default DATA_DIR to a stable home-based path (~/.batonboard/data) so
	// `server.db` doesn't move with the current working directory. Falls
	// back to ./data only when there's no resolvable home (e.g. some
	// containers) — set DATA_DIR explicitly there.
	dataDir := getenv("DATA_DIR", "")
	if dataDir == "" {
		if home, herr := os.UserHomeDir(); herr == nil && home != "" {
			dataDir = filepath.Join(home, ".batonboard", "data")
		} else {
			dataDir = "./data"
		}
	}
	if abs, absErr := filepath.Abs(dataDir); absErr == nil {
		dataDir = abs
	}

	archiveDir := getenv("ARCHIVE_DIR", filepath.Join(dataDir, "archives"))
	if abs, absErr := filepath.Abs(archiveDir); absErr == nil {
		archiveDir = abs
	}
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		slog.Warn("could not create archive dir; archiving will fail",
			"dir", archiveDir, "err", err)
	}

	serverURL := strings.TrimRight(getenv("SERVER_URL", "http://localhost:8787"), "/")
	dashboardURL := strings.TrimRight(getenv("DASHBOARD_URL", serverURL), "/")
	daemonDistDir := strings.TrimSpace(os.Getenv("DAEMON_DIST_DIR"))

	cfg := &Config{
		Port:               port,
		Host:               getenv("HOST", "127.0.0.1"),
		DataDir:            dataDir,
		FrontendDir:        os.Getenv("FRONTEND_DIR"),
		DBDriver:           strings.ToLower(getenv("DB_DRIVER", "sqlite")),
		DBHost:             os.Getenv("DB_SERVICE_HOST"),
		DBPort:             getenv("DB_SERVICE_PORT", "3306"),
		DBUser:             os.Getenv("DB_SERVICE_USER"),
		DBPassword:         os.Getenv("DB_SERVICE_PASSWORD"),
		DBName:             getenv("DB_SERVICE_NAME", "batonboard"),
		DBSSL:              getenvBool("DB_SERVICE_SSL", false),
		DBSSLVerify:        getenvBool("DB_SERVICE_SSL_VERIFY", false),
		DBMaxOpenConns:     getenvInt("DB_MAX_OPEN_CONNS", 20),
		DBMaxIdleConns:     getenvInt("DB_MAX_IDLE_CONNS", 5),
		DBConnMaxLifetime:  getenvDuration("DB_CONN_MAX_LIFETIME", time.Hour),
		DBConnMaxIdleTime:  getenvDuration("DB_CONN_MAX_IDLE_TIME", time.Minute),
		ArchiveDir:         archiveDir,
		ServerURL:          serverURL,
		DashboardURL:       dashboardURL,
		BasePath:           normalizeBasePath(os.Getenv("BASE_PATH")),
		CookieSecure:       getenvBool("COOKIE_SECURE", false),
		DevAuthBypassEmail: strings.TrimSpace(os.Getenv("DEV_AUTH_BYPASS_EMAIL")),
		ChatEnabled:        getenvBool("CHAT_ENABLED", false),
		AdminEmail:         strings.TrimSpace(getenv("ADMIN_EMAIL", "admin@example.com")),
		// Jira site is fixed server-side via ATLASSIAN_DOMAIN — the per-user
		// settings form no longer asks for it. The default is a placeholder;
		// set ATLASSIAN_DOMAIN to your real site to enable Jira integration.
		JiraBaseURL:   normalizeAtlassianDomain(getenv("ATLASSIAN_DOMAIN", "your-site.atlassian.net")),
		JiraEmail:     os.Getenv("ATLASSIAN_EMAIL"),
		JiraAPIToken:  os.Getenv("ATLASSIAN_API_TOKEN"),
		EncryptionKey: strings.TrimSpace(os.Getenv("ENCRYPTION_KEY")),
		DaemonDistDir: daemonDistDir,
		// Read back the version of the daemon binaries we serve, so the
		// "latest daemon" the update check compares against is exactly what
		// /dl/daemon would hand out (no drift). Absent manifest → empty → check off.
		LatestDaemonVersion: readDaemonVersion(daemonDistDir),

		DefaultMarketplaces: parseDefaultMarketplaces(
			os.Getenv("DEFAULT_MARKETPLACE_URL"),
			os.Getenv("DEFAULT_MARKETPLACE_BAKED_PATH"),
		),
	}
	if cfg.EncryptionKey == "" {
		slog.Warn("ENCRYPTION_KEY not set — per-user credential storage is disabled; " +
			"watchers will use only the global ATLASSIAN_*/GITHUB_TOKEN env creds")
	}
	if cfg.DevAuthBypassEmail != "" {
		slog.Warn("DEV_AUTH_BYPASS_EMAIL set — /dev/login is enabled. NEVER set this in production.",
			"email", cfg.DevAuthBypassEmail)
	}

	return cfg, nil
}

// readDaemonVersion reads the daemon version manifest "<distDir>/VERSION"
// written by scripts/release.sh next to the daemon binaries. A missing or
// unreadable file yields "" — disabling the daemon-update check rather than
// guessing — which is the right default for dev/local builds that ship no
// dist dir.
func readDaemonVersion(distDir string) string {
	if distDir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(distDir, "VERSION"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// MySQLTLSConfigName is the name the db package registers its RDS TLS config
// under (mysql.RegisterTLSConfig) and that MySQLDSN references via tls=...
// when DBSSL is on. Shared here so the DSN and the registration can't drift.
const MySQLTLSConfigName = "batonboard-rds"

// MySQLDSN builds the go-sql-driver/mysql DSN from the DB_SERVICE_* vars.
// Timestamps are stored as RFC3339 strings (not DATETIME), so parseTime is
// off; multiStatements lets a migration file run as one Exec. Targets
// MySQL 8.0+ (expression defaults + CHECK constraints in the schema).
//
// When DBSSL is set, tls=<MySQLTLSConfigName> selects the custom TLS config the
// db package registers at Open time (Amazon RDS CA bundle). The driver rejects
// an unregistered name, so registration must happen before sql.Open.
func (c *Config) MySQLDSN() string {
	dsn := fmt.Sprintf(
		"%s:%s@tcp(%s:%s)/%s?charset=utf8mb4&collation=utf8mb4_unicode_ci&parseTime=false&loc=UTC&multiStatements=true",
		c.DBUser, c.DBPassword, c.DBHost, c.DBPort, c.DBName,
	)
	if c.DBSSL {
		dsn += "&tls=" + MySQLTLSConfigName
	}
	return dsn
}

// MySQLServerDSN is MySQLDSN without a target database (empty path). It's used
// to connect to the server and `CREATE DATABASE IF NOT EXISTS` the schema
// before the database-bound connection in MySQLDSN — so a fresh RDS instance
// needs only a reachable account, no pre-created database.
func (c *Config) MySQLServerDSN() string {
	dsn := fmt.Sprintf(
		"%s:%s@tcp(%s:%s)/?charset=utf8mb4&collation=utf8mb4_unicode_ci&parseTime=false&loc=UTC&multiStatements=true",
		c.DBUser, c.DBPassword, c.DBHost, c.DBPort,
	)
	if c.DBSSL {
		dsn += "&tls=" + MySQLTLSConfigName
	}
	return dsn
}

// normalizeBasePath turns a BASE_PATH env value into a clean prefix: empty
// stays empty (served at root); otherwise a single leading slash and no
// trailing slash ("/kanban", "kanban/", "/kanban/" all → "/kanban").
func normalizeBasePath(v string) string {
	v = strings.Trim(strings.TrimSpace(v), "/")
	if v == "" {
		return ""
	}
	return "/" + v
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// normalizeAtlassianDomain turns the host-only ATLASSIAN_DOMAIN env
// value (e.g. "your-site.atlassian.net") into a full base URL so the
// rest of the codebase can keep passing a full URL around. Accepts
// values that already include a scheme so existing setups don't break,
// and trims the trailing slash so url.Parse sees a clean base.
func normalizeAtlassianDomain(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
		v = "https://" + v
	}
	return strings.TrimRight(v, "/")
}

func getenvBool(key string, fallback bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		// keep startup loud rather than silently flipping behavior
		panic(fmt.Sprintf("invalid bool for %s: %q", key, v))
	}
	return b
}

func getenvInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		panic(fmt.Sprintf("invalid int for %s: %q", key, v))
	}
	return n
}

// getenvDuration parses a Go duration string (e.g. "1h", "60s", "500ms").
// "0" disables the limit (database/sql treats a zero duration as "no limit").
func getenvDuration(key string, fallback time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		panic(fmt.Sprintf("invalid duration for %s: %q", key, v))
	}
	return d
}
