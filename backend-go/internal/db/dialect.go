package db

import "time"

// Dialect identifies the active SQL engine so the handful of query sites that
// can't be written portably (UPSERT, RETURNING) can branch.
type Dialect string

// The supported SQL dialects.
const (
	SQLite Dialect = "sqlite"
	MySQL  Dialect = "mysql"
)

// DialectFor maps a driver name ("sqlite"/"mysql") to a Dialect, defaulting to
// SQLite for anything unrecognised.
func DialectFor(driver string) Dialect {
	if driver == string(MySQL) {
		return MySQL
	}
	return SQLite
}

// InsertOrIgnore is the dialect's "insert, skip on unique/PK conflict" verb:
// "INSERT OR IGNORE" on SQLite, "INSERT IGNORE" on MySQL.
func (d Dialect) InsertOrIgnore() string {
	if d == MySQL {
		return "INSERT IGNORE"
	}
	return "INSERT OR IGNORE"
}

// NowISO returns the current time as an RFC3339 millisecond UTC string —
// exactly the shape strftime('%Y-%m-%dT%H:%M:%fZ','now') produced in SQLite.
// Used as a bound parameter wherever SQL previously generated the timestamp
// inline, so the same Go code works on every engine.
func NowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}
