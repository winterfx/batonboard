package watcher

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/db"
)

// Notifier is the dispatcher hook. When a watcher inserts a new task
// with auto_start=1, the runner calls Notify(agentID) so the per-agent
// dispatcher wakes up. server.Server exposes its private dispatcher
// through a public method that satisfies this interface — see
// cmd/server/main.go wiring.
type Notifier interface {
	Notify(agentID, userID string)
}

// TaskBroadcaster pushes a newly-imported task to the user's dashboards so
// the board updates live instead of only on a manual refresh. Satisfied by
// daemonws.Hub.BroadcastTaskUpdate — see cmd/server/main.go wiring.
type TaskBroadcaster interface {
	BroadcastTaskUpdate(userID, taskID string)
}

// CredsLoader returns credentials for (user, source). Returning nil is
// treated as "not configured" — the runner records last_error and
// skips. v1 implementation reads from env/config; later versions can
// look up per-user creds in a settings table.
type CredsLoader func(userID, source string) Credentials

// Options is what cmd/server/main.go assembles.
type Options struct {
	// TickInterval is how often the runner scans for due watchers. The
	// per-watcher cadence comes from watchers.interval_sec; this just
	// caps the latency of the next sweep. Default 15s.
	TickInterval time.Duration

	Notifier    Notifier
	Broadcaster TaskBroadcaster
	LoadCreds   CredsLoader

	// Dialect selects engine-specific SQL (the INSERT-ignore verb). Defaults
	// to SQLite when unset.
	Dialect db.Dialect
}

// Runner is the long-lived background worker.
type Runner struct {
	db   *sql.DB
	opts Options
}

// NewRunner builds a watcher Runner, applying default options (tick interval,
// dialect) for any zero-valued fields.
func NewRunner(conn *sql.DB, opts Options) *Runner {
	if opts.TickInterval == 0 {
		opts.TickInterval = 15 * time.Second
	}
	if opts.Dialect == "" {
		opts.Dialect = db.SQLite
	}
	return &Runner{db: conn, opts: opts}
}

// Run blocks until ctx is cancelled, ticking every TickInterval. One
// instance per process is enough.
func (r *Runner) Run(ctx context.Context) {
	t := time.NewTicker(r.opts.TickInterval)
	defer t.Stop()
	// Tick once at startup so newly-imported watchers don't wait the
	// full interval.
	r.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.tick(ctx)
		}
	}
}

type watcherRow struct {
	id         string
	userID     string
	source     string
	query      string
	agentID    sql.NullString
	titleTmpl  string
	promptTmpl string
	autoStart  bool
	cursor     sql.NullString
	reviewerID sql.NullString // template reviewer copied onto each imported task
}

func (r *Runner) tick(ctx context.Context) {
	// "Is it due?" used to be computed in SQL with strftime('%s', ...)
	// arithmetic, which is SQLite-only. Fetch the cadence inputs and decide
	// in Go so the query is engine-neutral.
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, user_id, source, query, agent_id,
		       title_tmpl, prompt_tmpl, auto_start, last_cursor,
		       interval_sec, last_run_at, reviewer_id
		FROM watchers
		WHERE enabled = 1`)
	if err != nil {
		slog.Warn("watcher: select due", "err", err)
		return
	}
	now := time.Now().UTC()
	var due []watcherRow
	for rows.Next() {
		var w watcherRow
		var auto, intervalSec int
		var lastRun sql.NullString
		if err := rows.Scan(&w.id, &w.userID, &w.source, &w.query, &w.agentID,
			&w.titleTmpl, &w.promptTmpl, &auto, &w.cursor, &intervalSec, &lastRun, &w.reviewerID); err != nil {
			slog.Warn("watcher: scan", "err", err)
			continue
		}
		if !watcherDue(now, lastRun, intervalSec) {
			continue
		}
		w.autoStart = auto != 0
		due = append(due, w)
	}
	_ = rows.Close()

	for _, w := range due {
		r.runOne(ctx, w)
	}
}

// watcherDue reports whether a watcher should run now: never-run watchers are
// always due; otherwise at least interval_sec must have elapsed since
// last_run_at. An unparseable last_run_at is treated as due (fail toward
// running rather than silently stalling the watcher forever).
func watcherDue(now time.Time, lastRun sql.NullString, intervalSec int) bool {
	if !lastRun.Valid || lastRun.String == "" {
		return true
	}
	last, err := time.Parse("2006-01-02T15:04:05.000Z", lastRun.String)
	if err != nil {
		if last, err = time.Parse(time.RFC3339, lastRun.String); err != nil {
			return true
		}
	}
	return now.Sub(last) >= time.Duration(intervalSec)*time.Second
}

func (r *Runner) runOne(ctx context.Context, w watcherRow) {
	src := Get(w.source)
	if src == nil {
		r.recordError(ctx, w.id, "unknown source: "+w.source)
		return
	}
	var creds Credentials
	if r.opts.LoadCreds != nil {
		creds = r.opts.LoadCreds(w.userID, w.source)
	}
	res, err := src.Fetch(ctx, FetchRequest{
		UserID: w.userID,
		Query:  w.query,
		Cursor: w.cursor.String,
		Creds:  creds,
	})
	if err != nil {
		r.recordError(ctx, w.id, err.Error())
		return
	}
	for _, it := range res.Items {
		r.insertItem(ctx, w, it)
	}
	r.recordOK(ctx, w.id, res.NextCursor)
}

// insertItem writes one Item into tasks. Dedup is free — the existing
// idx_tasks_external unique index makes INSERT OR IGNORE a no-op when
// the same (user, source, key) has been seen before, so adapters are
// allowed to over-report.
func (r *Runner) insertItem(ctx context.Context, w watcherRow, it Item) {
	vars := mergeFields(w, it)
	title := render(w.titleTmpl, vars)
	if title == "" {
		title = it.Title
	}
	prompt := render(w.promptTmpl, vars)

	// Resolve the task reviewer (whose runtime runs it) by a 3-tier rule:
	//   1. the watcher's explicit reviewer, if set — e.g. PCT-style tickets
	//      that carry no Jira assignee but still need a fixed owner;
	//   2. otherwise the Jira assignee mapped to a local user by email;
	//   3. otherwise leave it unassigned (reviewer NULL) — the task parks in
	//      todo and an admin assigns it from the board; nobody auto-runs it.
	reviewerID := ""
	if w.reviewerID.Valid && w.reviewerID.String != "" {
		reviewerID = w.reviewerID.String
	} else if email := strings.TrimSpace(it.Fields["jira_assignee_email"]); email != "" {
		reviewerID = r.userIDByEmail(ctx, email)
	}
	var reviewerArg any
	if reviewerID != "" {
		reviewerArg = reviewerID
	}
	taskID := uuid.NewString()
	res, err := r.db.ExecContext(ctx, fmt.Sprintf(`
		%s INTO tasks
			(id, user_id, title, description, priority, status,
			 assigned_agent_id, external_source, external_key, reviewer_id)
		VALUES (?, ?, ?, ?, ?, 'todo', ?, ?, ?, ?)`, r.opts.Dialect.InsertOrIgnore()),
		taskID, w.userID, title, prompt, nullPriority(it.Priority),
		w.agentID, w.source, it.Key, reviewerArg)
	if err != nil {
		slog.Warn("watcher: insert task", "watcher", w.id, "key", it.Key, "err", err)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return // dedup hit — already imported
	}
	// Push the fresh row to the dashboards so the board updates live. Auto-start
	// tasks also get a later task_update when the dispatcher claims them, but a
	// non-auto-start import would otherwise stay invisible until a manual refresh.
	// Target the reviewer (the task shows on their board); a parked task has no
	// reviewer, so fall back to the watcher owner (admin) who assigns it.
	if r.opts.Broadcaster != nil {
		broadcastTo := w.userID
		if reviewerID != "" {
			broadcastTo = reviewerID
		}
		r.opts.Broadcaster.BroadcastTaskUpdate(broadcastTo, taskID)
	}
	// Dispatch runs on the reviewer's runtime, so wake the reviewer's consumer.
	// Parked tasks (no reviewer resolved) wait for a manual assignment instead.
	if reviewerID != "" && w.autoStart && w.agentID.Valid && r.opts.Notifier != nil {
		r.opts.Notifier.Notify(w.agentID.String, reviewerID)
	}
}

// userIDByEmail returns the local user id whose email matches (case-
// insensitively), or "" when no user matches — the caller then parks the
// imported task. lower() is used instead of a COLLATE clause so the same
// query works on both SQLite and MySQL.
func (r *Runner) userIDByEmail(ctx context.Context, email string) string {
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM users WHERE lower(email) = lower(?)`, email).Scan(&id)
	if err != nil {
		return ""
	}
	return id
}

func mergeFields(w watcherRow, it Item) map[string]string {
	out := map[string]string{
		"external_key": it.Key,
		"external_url": it.URL,
		"title":        it.Title,
		"description":  it.Description,
		"priority":     it.Priority,
	}
	for k, v := range it.Fields {
		out[k] = v
	}
	return out
}

// nullPriority coerces a source-supplied priority into something the
// tasks.priority CHECK accepts. Only high/medium/low are valid; anything
// else (empty, an unmapped Jira scheme like "p3", a GitHub label, …) becomes
// NULL. Without this fallback an invalid value makes the INSERT OR IGNORE
// silently drop the entire row, so the task never imports and nothing is
// logged — a far worse failure than just losing the priority badge.
func nullPriority(p string) any {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "high", "medium", "low":
		return strings.ToLower(strings.TrimSpace(p))
	default:
		return nil
	}
}

func (r *Runner) recordOK(ctx context.Context, watcherID, cursor string) {
	var cur any
	if cursor != "" {
		cur = cursor
	}
	now := db.NowISO()
	_, err := r.db.ExecContext(ctx, `
		UPDATE watchers
		SET last_cursor = COALESCE(?, last_cursor),
		    last_run_at = ?,
		    last_error = NULL,
		    updated_at = ?
		WHERE id = ?`, cur, now, now, watcherID)
	if err != nil {
		slog.Warn("watcher: record ok", "watcher", watcherID, "err", err)
	}
}

func (r *Runner) recordError(ctx context.Context, watcherID, msg string) {
	now := db.NowISO()
	_, err := r.db.ExecContext(ctx, `
		UPDATE watchers
		SET last_run_at = ?,
		    last_error = ?,
		    updated_at = ?
		WHERE id = ?`, now, msg, now, watcherID)
	if err != nil {
		slog.Warn("watcher: record error", "watcher", watcherID, "err", err)
	}
}
