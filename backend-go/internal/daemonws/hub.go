// Package daemonws is the in-memory WebSocket hub. It holds the live
// connections from daemons and from dashboard browsers, ferries frames
// between them, and pushes runtime online/offline state to dashboard
// subscribers.
//
// State here is intentionally non-durable: a `daemon_connections` table is
// the kind of bookkeeping multica needs because it scales out across
// multiple server processes — batonboard runs single-instance, so the
// `runtimes` table is the authoritative pointer and this hub only owns
// the live socket map.
package daemonws

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/internal/pairing"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// extractSessionID best-effort reads meta["session_id"] from a done frame.
func extractSessionID(meta json.RawMessage) string {
	return metaString(meta, "session_id")
}

// metaString best-effort reads a string field from a task_event meta object.
func metaString(meta json.RawMessage, key string) string {
	if len(meta) == 0 {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(meta, &m); err != nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// extractDurationMs best-effort reads meta["duration_ms"] from a done frame.
// JSON numbers decode as float64; 0 means "not reported" (e.g. Codex).
func extractDurationMs(meta json.RawMessage) int64 {
	if len(meta) == 0 {
		return 0
	}
	var m map[string]any
	if err := json.Unmarshal(meta, &m); err != nil {
		return 0
	}
	if v, ok := m["duration_ms"].(float64); ok && v > 0 {
		return int64(v)
	}
	return 0
}

// turnUsage holds the token/cost deltas a done frame reports for one turn.
// Zero fields are no-op adds (Codex, or a run that failed before its result).
type turnUsage struct {
	inputTokens              int64
	outputTokens             int64
	cacheCreationInputTokens int64
	cacheReadInputTokens     int64
	costUSD                  float64
}

// extractUsage best-effort reads the token/cost fields from a done frame's
// meta. JSON numbers decode as float64.
func extractUsage(meta json.RawMessage) turnUsage {
	var u turnUsage
	if len(meta) == 0 {
		return u
	}
	var m map[string]any
	if err := json.Unmarshal(meta, &m); err != nil {
		return u
	}
	num := func(key string) float64 {
		if v, ok := m[key].(float64); ok {
			return v
		}
		return 0
	}
	u.inputTokens = int64(num("input_tokens"))
	u.outputTokens = int64(num("output_tokens"))
	u.cacheCreationInputTokens = int64(num("cache_creation_input_tokens"))
	u.cacheReadInputTokens = int64(num("cache_read_input_tokens"))
	u.costUSD = num("cost_usd")
	return u
}

const (
	heartbeatInterval = 15 * time.Second
	heartbeatTimeout  = 45 * time.Second // 3 missed beats → offline
	writeTimeout      = 5 * time.Second
	pingInterval      = 30 * time.Second
)

// Hub owns the in-memory WS connection state. Construct with New, then
// call Mount to attach /ws/daemon + /ws/dashboard, and Run to start the
// watchdog goroutine.
type Hub struct {
	db      *sql.DB
	auth    *auth.Service
	dialect db.Dialect
	now     func() time.Time

	mu          sync.RWMutex
	byRuntimeID map[string]*daemonConn
	dashByUser  map[string]map[*dashboardConn]struct{}

	// onConversationTerminal is called after a chat-mode conversation turn
	// reaches a terminal state, with the finished turn's id (for the parallel
	// barrier). See SetOnConversationTerminal; nil-safe.
	onConversationTerminal func(userID, conversationID, turnID string)

	// onTeamCall is called for daemon-initiated team tool calls (req:team_call).
	// See SetOnTeamCall; nil-safe.
	onTeamCall func(userID string, req protocol.ReqTeamCall) protocol.RespTeamCall

	// onTaskTerminal is called after a task reaches a terminal state
	// (`done` frame ingested, cancel, or orphaned by a daemon
	// disconnect). The server uses it to wake the per-agent dispatcher
	// so the next `todo` for that agent can run. Set via
	// SetOnTaskTerminal; nil-safe.
	onTaskTerminal func(userID, agentID string)

	// onTaskReview is called when a task enters `review` status. Used
	// for external notifications (Teams webhook). Set via
	// SetOnTaskReview; nil-safe.
	onTaskReview func(userID, taskID, taskTitle string)

	// onRuntimeOnline fires after a daemon's `register` frame is
	// ingested — i.e. the daemon is both in byRuntimeID and has
	// confirmed identity. The server uses it to re-Notify the
	// dispatchers for any agents on that runtime that already had
	// todos waiting (which is the common case after a server restart
	// where the daemon connects slightly after BootstrapQueues fires
	// — without this re-poke, the initial dispatch hits
	// ErrRuntimeOffline, rolls back, and the todo sits forever). Set
	// via SetOnRuntimeOnline; nil-safe.
	onRuntimeOnline func(userID, runtimeID string)

	// serverVersion is this server's own build version, surfaced by the About
	// endpoint. It is NOT used to judge daemons — that's latestDaemonVersion.
	// Set via SetVersions.
	serverVersion string

	// latestDaemonVersion is the version of the daemon binaries this server
	// serves (config.LatestDaemonVersion). A runtime reporting a different
	// concrete version gets flagged for update. Empty or "dev" disables the
	// check. Set via SetVersions.
	latestDaemonVersion string

	// serverURL is this server's public base URL, used to build the same-origin
	// `curl … /install.sh | sh` command the portal shows for stale daemons.
	// Set via SetVersions.
	serverURL string
}

// New constructs a Hub.
func New(conn *sql.DB, authSvc *auth.Service, dialect db.Dialect) *Hub {
	return &Hub{
		db:          conn,
		auth:        authSvc,
		dialect:     dialect,
		now:         time.Now,
		byRuntimeID: map[string]*daemonConn{},
		dashByUser:  map[string]map[*dashboardConn]struct{}{},
	}
}

// daemonUpdateAvailable reports whether a daemon reporting daemonVer should be
// prompted to update to latestVer (the version of the daemon binaries the
// server serves). Only a concrete mismatch between two stamped versions
// prompts: an empty or "dev" version on either side disables the check —
// covering dev/unstamped daemons and servers that ship no daemon dist dir.
func daemonUpdateAvailable(daemonVer, latestVer string) bool {
	return latestVer != "" && latestVer != "dev" &&
		daemonVer != "" && daemonVer != "dev" &&
		daemonVer != latestVer
}

// SetVersions records this server's own build version (for the About
// endpoint), the version of the daemon binaries it serves (the baseline the
// update check compares connected daemons against), and the public server URL
// (used to build the install command shown for stale daemons). Call once at
// startup.
func (h *Hub) SetVersions(serverVer, latestDaemonVer, serverURL string) {
	h.serverVersion = serverVer
	h.latestDaemonVersion = latestDaemonVer
	h.serverURL = serverURL
}

// ServerVersion returns this server's build version (empty/"dev" for
// unstamped local builds). Used by the About endpoint.
func (h *Hub) ServerVersion() string {
	return h.serverVersion
}

// SetOnTaskTerminal registers a callback invoked once per task that
// reaches a terminal state. agentID is best-effort — empty if the task
// row no longer has an assigned agent.
func (h *Hub) SetOnTaskTerminal(fn func(userID, agentID string)) {
	h.onTaskTerminal = fn
}

// SetOnTaskReview registers a callback invoked when a task enters review.
func (h *Hub) SetOnTaskReview(fn func(userID, taskID, taskTitle string)) {
	h.onTaskReview = fn
}

// SetOnRuntimeOnline registers a callback invoked once per `register`
// frame ingested. See onRuntimeOnline doc.
func (h *Hub) SetOnRuntimeOnline(fn func(userID, runtimeID string)) {
	h.onRuntimeOnline = fn
}

func (h *Hub) fireRuntimeOnline(userID, runtimeID string) {
	if h.onRuntimeOnline == nil {
		return
	}
	h.onRuntimeOnline(userID, runtimeID)
}

func (h *Hub) fireTerminal(userID, taskID string) {
	if h.onTaskTerminal == nil {
		return
	}
	var agentID sql.NullString
	_ = h.db.QueryRow(`SELECT assigned_agent_id FROM tasks WHERE id=?`, taskID).Scan(&agentID)
	h.onTaskTerminal(userID, agentID.String)
}

// HandleDaemon serves the daemon WS endpoint. Authed via the mdt_ token in
// the Authorization header (no browser, so no cookie).
func (h *Hub) HandleDaemon(w http.ResponseWriter, r *http.Request) { h.handleDaemon(w, r) }

// HandleDashboard serves the dashboard WS endpoint. Authed via the
// ot_session cookie.
func (h *Hub) HandleDashboard(w http.ResponseWriter, r *http.Request) { h.handleDashboard(w, r) }

// BroadcastToUser pushes a pre-encoded frame to every dashboard client of
// userID. Drops on backpressure.
func (h *Hub) BroadcastToUser(userID string, frame []byte) {
	h.mu.RLock()
	clients := h.dashByUser[userID]
	for c := range clients {
		select {
		case c.send <- frame:
		default:
		}
	}
	h.mu.RUnlock()
}

// BroadcastTaskUpdate loads the task row and pushes a task_update frame to the
// dashboards of everyone who can see the task — its creator AND its reviewer
// (they may differ now that a task runs on the reviewer's runtime). The userID
// arg is the caller's hint and is included as a recipient too; recipient
// selection is driven by the row, so callers don't need to know both parties.
func (h *Hub) BroadcastTaskUpdate(userID, taskID string) {
	row, ok := h.loadTaskRow(taskID)
	if !ok {
		return
	}
	msg, err := protocol.Encode("task_update", row)
	if err != nil {
		return
	}
	h.broadcastToUsers(msg, userID, asMapString(row["user_id"]), asMapString(row["reviewer_id"]))
}

// broadcastToUsers pushes a frame to each distinct non-empty userID.
func (h *Hub) broadcastToUsers(frame []byte, userIDs ...string) {
	seen := map[string]bool{}
	for _, uid := range userIDs {
		if uid == "" || seen[uid] {
			continue
		}
		seen[uid] = true
		h.BroadcastToUser(uid, frame)
	}
}

// asMapString coerces a map[string]any value to a string ("" when nil/non-string).
func asMapString(v any) string {
	s, _ := v.(string)
	return s
}

// BroadcastTaskDelete tells the user's dashboards to drop the row. Sent
// after the task is deleted from the DB.
func (h *Hub) BroadcastTaskDelete(userID, taskID string) {
	msg, err := protocol.Encode("task_delete", map[string]string{"id": taskID})
	if err != nil {
		return
	}
	h.BroadcastToUser(userID, msg)
}

// loadTaskRow fetches a task by id as a plain map for broadcasting. Includes
// user_id (creator) and reviewer_id so dashboards can recompute who may act on
// it.
func (h *Hub) loadTaskRow(taskID string) (map[string]any, bool) {
	var (
		id, title, status, createdAt, updatedAt                                            string
		desc, priority, agentID, startedAt, finishedAt, conclusion, archivedAt, reviewerID sql.NullString
		userID                                                                             string
		inTok, outTok, cacheCreateTok, cacheReadTok                                        int64
		costUSD                                                                            float64
	)
	err := h.db.QueryRow(
		`
		SELECT id, title, description, status, priority, assigned_agent_id,
		       started_at, finished_at, conclusion, created_at, updated_at, archived_at,
		       input_tokens, output_tokens, cache_creation_input_tokens,
		       cache_read_input_tokens, cost_usd, user_id, reviewer_id
		FROM tasks WHERE id = ?`, taskID,
	).Scan(&id, &title, &desc, &status, &priority, &agentID, &startedAt, &finishedAt,
		&conclusion, &createdAt, &updatedAt, &archivedAt,
		&inTok, &outTok, &cacheCreateTok, &cacheReadTok, &costUSD, &userID, &reviewerID)
	if err != nil {
		return nil, false
	}
	return map[string]any{
		"id": id, "title": title, "description": desc.String,
		"status": status, "priority": priority.String,
		"assigned_agent_id": agentID.String,
		"started_at":        startedAt.String, "finished_at": finishedAt.String,
		"conclusion": conclusion.String,
		"created_at": createdAt, "updated_at": updatedAt,
		"archived_at":                 archivedAt.String,
		"input_tokens":                inTok,
		"output_tokens":               outTok,
		"cache_creation_input_tokens": cacheCreateTok,
		"cache_read_input_tokens":     cacheReadTok,
		"cost_usd":                    costUSD,
		"user_id":                     userID,
		"reviewer_id":                 reviewerID.String,
	}, true
}

// LiveRuntimeInfo returns the live capabilities and online status for a runtime
// from its open daemon connection, if any. Used by the read-only team-runtimes
// view to merge live state onto DB rows without a per-user snapshot.
func (h *Hub) LiveRuntimeInfo(runtimeID string) (caps []protocol.Capability, online bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if dc, ok := h.byRuntimeID[runtimeID]; ok {
		return dc.snapshotCaps(), true
	}
	return nil, false
}

// Run starts the heartbeat watchdog goroutine. Returns when ctx is done.
func (h *Hub) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.sweepStaleHeartbeats()
		}
	}
}

// SnapshotForUser returns the current set of runtime states for a user.
// Used to seed a freshly-connected dashboard client.
func (h *Hub) SnapshotForUser(ctx context.Context, userID string) ([]protocol.RuntimeState, error) {
	// Pull all runtimes for the user from the DB (authoritative ownership).
	rows, err := h.db.QueryContext(ctx, `
		SELECT id, name, hostname, os, arch, status, last_seen_at
		FROM runtimes WHERE user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []protocol.RuntimeState
	h.mu.RLock()
	defer h.mu.RUnlock()
	for rows.Next() {
		var (
			rs                                      protocol.RuntimeState
			hostname, osStr, arch, status, lastSeen sql.NullString
		)
		if err := rows.Scan(&rs.RuntimeID, &rs.Name, &hostname, &osStr, &arch, &status, &lastSeen); err != nil {
			return nil, err
		}
		rs.Hostname = hostname.String
		rs.OS = osStr.String
		rs.Arch = arch.String
		rs.Status = status.String
		rs.LastSeenAt = lastSeen.String
		// Live capabilities from the open WS, if any.
		if dc, ok := h.byRuntimeID[rs.RuntimeID]; ok {
			rs.Capabilities = dc.snapshotCaps()
			rs.Status = "online"
		}
		out = append(out, rs)
	}
	return out, rows.Err()
}

// --- daemon endpoint ----------------------------------------------------

func (h *Hub) handleDaemon(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "missing_token")
		return
	}
	runtimeID, userID, ok, err := pairing.LookupRuntimeByToken(r.Context(), h.db, token)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "token_lookup")
		return
	}
	if !ok {
		writeError(w, http.StatusUnauthorized, "bad_token")
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns:     []string{"*"}, // daemons aren't browsers; CORS is moot
		InsecureSkipVerify: false,
	})
	if err != nil {
		slog.Warn("daemon ws accept", "err", err)
		return
	}
	// 64 MiB cap. Most frames (heartbeat / register / agent stream events)
	// are kilobytes. The big one is RespReadSessionJSONL during archive,
	// which carries the full claude session transcript — real-world claude
	// runs (lots of tool I/O) routinely produce 5-30 MB transcripts. The
	// old 1 MiB cap killed the WS the moment archive hit a chunky session.
	conn.SetReadLimit(64 << 20)

	dc := &daemonConn{
		hub:       h,
		conn:      conn,
		userID:    userID,
		runtimeID: runtimeID,
		caps:      nil,
		lastSeen:  h.now(),
		pending:   newPendingRPC(),
	}
	h.registerDaemon(dc)
	defer h.unregisterDaemon(dc)
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	dc.runLoop(r.Context())
}

func (h *Hub) registerDaemon(dc *daemonConn) {
	h.mu.Lock()
	if existing, ok := h.byRuntimeID[dc.runtimeID]; ok {
		// Same runtime reconnecting — boot the older socket so we don't
		// fan out to a zombie.
		_ = existing.conn.Close(websocket.StatusPolicyViolation, "superseded")
	}
	h.byRuntimeID[dc.runtimeID] = dc
	h.mu.Unlock()
}

func (h *Hub) unregisterDaemon(dc *daemonConn) {
	h.mu.Lock()
	if cur, ok := h.byRuntimeID[dc.runtimeID]; ok && cur == dc {
		delete(h.byRuntimeID, dc.runtimeID)
	}
	h.mu.Unlock()

	// Flip DB → offline + broadcast.
	_, _ = h.db.ExecContext(context.Background(),
		`UPDATE runtimes SET status='offline' WHERE id = ?`, dc.runtimeID)
	h.broadcastRuntimeState(dc.userID, dc.runtimeID)

	// Fail any tasks that were running on this runtime — without the daemon
	// they're orphaned and would otherwise stay stuck in "running" forever.
	h.failOrphanedTasks(dc.userID, dc.runtimeID)
}

// failOrphanedTasks finds tasks in 'running' that were dispatched to runtimeID
// (tasks.chosen_runtime_id) and flips them to 'done' with
// conclusion='daemon_disconnected'. Broadcasts a task_update for each.
//
// Also fires the terminal callback so the dispatcher can advance the
// agent's queue once the daemon reconnects (the next call will hit
// ErrRuntimeOffline and re-revert; the next reconnect will retry).
func (h *Hub) failOrphanedTasks(userID, runtimeID string) {
	// Scope by the REVIEWER (the runtime owner), not the creator: a task runs
	// on its reviewer's runtime, so a cross-member task has user_id=creator but
	// reviewer_id=runtime owner. chosen_runtime_id already pins the runtime;
	// the reviewer guard mirrors the dispatcher's COALESCE(reviewer_id,user_id).
	rows, err := h.db.Query(
		`
		SELECT id, assigned_agent_id FROM tasks
		WHERE status = 'running' AND chosen_runtime_id = ? AND COALESCE(reviewer_id, user_id) = ?`,
		runtimeID, userID,
	)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	type orphan struct{ id, agentID string }
	var orphans []orphan
	for rows.Next() {
		var o orphan
		if err := rows.Scan(&o.id, &o.agentID); err == nil {
			orphans = append(orphans, o)
		}
	}
	for _, o := range orphans {
		dcNow := db.NowISO()
		_, _ = h.db.Exec(`
			UPDATE tasks SET status='done', conclusion='daemon_disconnected',
			finished_at=?, updated_at=? WHERE id=?`, dcNow, dcNow, o.id)
		h.BroadcastTaskUpdate(userID, o.id)
		if h.onTaskTerminal != nil {
			h.onTaskTerminal(userID, o.agentID)
		}
	}
}

// --- dashboard endpoint -------------------------------------------------

func (h *Hub) handleDashboard(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie("ot_session")
	if err != nil || cookie.Value == "" {
		writeError(w, http.StatusUnauthorized, "missing_session")
		return
	}
	user, err := h.auth.LookupSession(r.Context(), cookie.Value)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "session_lookup")
		return
	}
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"*"},
	})
	if err != nil {
		slog.Warn("dashboard ws accept", "err", err)
		return
	}

	dc := &dashboardConn{
		hub:    h,
		conn:   conn,
		userID: user.ID,
		send:   make(chan []byte, 16),
	}
	h.registerDashboard(dc)
	defer h.unregisterDashboard(dc)
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	// Seed initial snapshot.
	snap, err := h.SnapshotForUser(r.Context(), user.ID)
	if err == nil {
		for _, rs := range snap {
			if msg, err := protocol.Encode(protocol.TypeRuntimeState, rs); err == nil {
				select {
				case dc.send <- msg:
				default:
				}
			}
		}
	}

	dc.runLoop(r.Context())
}

func (h *Hub) registerDashboard(dc *dashboardConn) {
	h.mu.Lock()
	if _, ok := h.dashByUser[dc.userID]; !ok {
		h.dashByUser[dc.userID] = map[*dashboardConn]struct{}{}
	}
	h.dashByUser[dc.userID][dc] = struct{}{}
	h.mu.Unlock()
}

func (h *Hub) unregisterDashboard(dc *dashboardConn) {
	h.mu.Lock()
	if set, ok := h.dashByUser[dc.userID]; ok {
		delete(set, dc)
		if len(set) == 0 {
			delete(h.dashByUser, dc.userID)
		}
	}
	h.mu.Unlock()
}

// --- broadcast ----------------------------------------------------------

// broadcastRuntimeState pushes a current snapshot of one runtime to all
// of its owning user's dashboard clients.
func (h *Hub) broadcastRuntimeState(userID, runtimeID string) {
	rs, ok := h.buildRuntimeState(userID, runtimeID)
	if !ok {
		return
	}
	msg, err := protocol.Encode(protocol.TypeRuntimeState, rs)
	if err != nil {
		slog.Warn("encode runtime_state", "err", err)
		return
	}
	h.mu.RLock()
	clients := h.dashByUser[userID]
	for c := range clients {
		select {
		case c.send <- msg:
		default:
			// Drop on backpressure — dashboard will catch up on reconnect.
		}
	}
	h.mu.RUnlock()
}

// buildRuntimeState combines the DB row and the live WS state.
func (h *Hub) buildRuntimeState(userID, runtimeID string) (protocol.RuntimeState, bool) {
	var (
		rs                                                 protocol.RuntimeState
		hostname, osStr, arch, status, lastSeen, daemonVer sql.NullString
		ownerID                                            string
	)
	err := h.db.QueryRow(
		`
		SELECT id, name, hostname, os, arch, status, last_seen_at, daemon_version, user_id
		FROM runtimes WHERE id = ?`, runtimeID,
	).Scan(&rs.RuntimeID, &rs.Name, &hostname, &osStr, &arch, &status, &lastSeen, &daemonVer, &ownerID)
	if err != nil {
		return rs, false
	}
	if ownerID != userID {
		return rs, false // shouldn't happen, but defensive
	}
	rs.Hostname = hostname.String
	rs.OS = osStr.String
	rs.Arch = arch.String
	rs.Status = status.String
	rs.LastSeenAt = lastSeen.String
	rs.DaemonVersion = daemonVer.String
	rs.LatestVersion = h.latestDaemonVersion
	// Flag stale daemons against the version of the daemon WE serve (decoupled
	// from the server's own version).
	rs.UpdateAvailable = daemonUpdateAvailable(daemonVer.String, h.latestDaemonVersion)
	if rs.UpdateAvailable && h.serverURL != "" {
		// Same-origin, no-auth, in-place overwrite — always valid, unlike an
		// external release link that may 404 for a non-tag build.
		rs.InstallCommand = "curl -fsSL " + h.serverURL + "/install.sh | sh"
	}

	h.mu.RLock()
	if dc, ok := h.byRuntimeID[runtimeID]; ok {
		rs.Capabilities = dc.snapshotCaps()
		rs.Status = "online"
	}
	h.mu.RUnlock()
	return rs, true
}

// --- task_event ingest --------------------------------------------------

// ingestTaskEvent persists the meaningful event types as message rows,
// updates task status on `done`, and fans the event out to the user's
// dashboard clients.
//
// We deliberately don't persist `status` events (session_id/usage) — those
// flow through the WS frame so dashboards keep state, but they're not
// durable artifacts. Likewise streaming `thinking` is fan-out only.
func (h *Hub) ingestTaskEvent(ctx context.Context, userID string, ev protocol.TaskEvent) {
	// A task runs on its REVIEWER's runtime, so the daemon reporting events
	// (userID = the runtime's owner) must be the task's reviewer — not
	// necessarily its creator. Verify reviewer == userID (defense against
	// cross-tenant abuse if a daemon's runtime row got reassigned).
	var reviewer string
	err := h.db.QueryRowContext(ctx,
		`SELECT COALESCE(reviewer_id, user_id) FROM tasks WHERE id = ?`, ev.TaskID).Scan(&reviewer)
	if err != nil || reviewer != userID {
		return
	}

	switch ev.Kind {
	case protocol.TaskEventStatus:
		// The daemon owns the per-task workspace path (derived from the task
		// id); it reports the absolute path back via a status event so the
		// server can persist it for the UI (deep-links, cleanup hint). Other
		// status fields (session_id/usage) flow through to dashboards but
		// aren't persisted here.
		if ws := metaString(ev.Meta, "workspace_path"); ws != "" {
			_, _ = h.db.ExecContext(ctx,
				`UPDATE tasks SET workspace_path=? WHERE id=?`, ws, ev.TaskID)
		}
	case protocol.TaskEventText, protocol.TaskEventToolUse,
		protocol.TaskEventToolResult, protocol.TaskEventError:
		role := "agent"
		if ev.Kind == protocol.TaskEventError {
			role = "system"
		}
		var meta sql.NullString
		if len(ev.Meta) > 0 {
			meta = sql.NullString{String: string(ev.Meta), Valid: true}
		}
		name := sql.NullString{String: ev.Name, Valid: ev.Name != ""}
		_, _ = h.db.ExecContext(ctx, `
			INSERT INTO messages (id, task_id, role, kind, content, meta, name)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			uuid.NewString(), ev.TaskID, role, ev.Kind, ev.Content, meta, name)
	case protocol.TaskEventDone:
		status := ev.Status
		if status == "" {
			status = "review"
		}
		conclusion := sql.NullString{String: ev.Content, Valid: ev.Content != ""}
		// Pull session_id from meta if present so the next chat turn can
		// pass --resume back through.
		sid := extractSessionID(ev.Meta)
		var sidArg any
		if sid != "" {
			sidArg = sid
		}
		// Accumulate the agent's self-reported turn duration across runs/
		// retries/chats so run_duration_ms reflects total compute, not just
		// the last turn. 0 (Codex, or a run that failed pre-result) is a
		// no-op add.
		durationMs := extractDurationMs(ev.Meta)
		// Accumulate the turn's token usage and cost the same way as duration,
		// so the task row carries the conversation's running total (survives
		// reloads, answers "how much did this conversation cost").
		u := extractUsage(ev.Meta)
		doneNow := db.NowISO()
		_, _ = h.db.ExecContext(ctx, `
			UPDATE tasks
			SET status=?, finished_at=?, updated_at=?,
			    conclusion=COALESCE(?, conclusion),
			    agent_session_id=COALESCE(?, agent_session_id),
			    run_duration_ms=run_duration_ms + ?,
			    input_tokens=input_tokens + ?,
			    output_tokens=output_tokens + ?,
			    cache_creation_input_tokens=cache_creation_input_tokens + ?,
			    cache_read_input_tokens=cache_read_input_tokens + ?,
			    cost_usd=cost_usd + ?
			WHERE id=?`, status, doneNow, doneNow, conclusion, sidArg, durationMs,
			u.inputTokens, u.outputTokens, u.cacheCreationInputTokens,
			u.cacheReadInputTokens, u.costUSD, ev.TaskID)
		h.BroadcastTaskUpdate(userID, ev.TaskID)
		h.fireTerminal(userID, ev.TaskID)
		if status == "review" && h.onTaskReview != nil {
			var title string
			_ = h.db.QueryRow(`SELECT title FROM tasks WHERE id=?`, ev.TaskID).Scan(&title)
			go h.onTaskReview(userID, ev.TaskID, title)
		}
	}

	// Forward every event to dashboards (including thinking/status).
	if msg, err := protocol.Encode(protocol.TypeTaskEvent, ev); err == nil {
		h.BroadcastToUser(userID, msg)
	}
}

// --- watchdog -----------------------------------------------------------

func (h *Hub) sweepStaleHeartbeats() {
	now := h.now()
	var stale []*daemonConn
	h.mu.RLock()
	for _, dc := range h.byRuntimeID {
		dc.mu.RLock()
		idle := now.Sub(dc.lastSeen)
		dc.mu.RUnlock()
		if idle > heartbeatTimeout {
			stale = append(stale, dc)
		}
	}
	h.mu.RUnlock()
	for _, dc := range stale {
		slog.Info("daemon heartbeat stale", "runtime", dc.runtimeID, "idle_ms", time.Since(dc.lastSeen).Milliseconds())
		_ = dc.conn.Close(websocket.StatusGoingAway, "heartbeat_timeout")
	}
}

// --- helpers ------------------------------------------------------------

func bearerToken(r *http.Request) string {
	const prefix = "Bearer "
	v := r.Header.Get("Authorization")
	if !strings.HasPrefix(v, prefix) {
		return ""
	}
	return strings.TrimSpace(v[len(prefix):])
}

func writeError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}
