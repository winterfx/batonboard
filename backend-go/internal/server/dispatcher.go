// Per-agent task dispatcher. One goroutine per agent runs a consumer
// over that agent's `todo` queue: pick the highest-priority todo,
// atomically flip it to `running`, send a `run_task` frame to the
// daemon. Done/failed/cancel events trigger Notify(agentID) which lets
// the consumer pick up the next todo.
//
// Agents have a max_concurrent setting (1–5). The capacity invariant is
// enforced inside a single conditional UPDATE — see claimNextTodo — so
// manual /start and the dispatcher can't both exceed the limit.
//
// Only `running` tasks count toward capacity. Tasks in `review` are
// awaiting human sign-off and don't block the agent from picking up
// the next todo — the user processes review backlogs out-of-band,
// and we'd rather keep the agent busy than serialize it on the
// human's review cadence.
package server

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/winterfx/batonboard/backend-go/internal/daemonws"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

type dispatcher struct {
	db      *sql.DB
	hub     *daemonws.Hub
	dialect db.Dialect

	mu     sync.Mutex
	notify map[string]chan struct{} // (agentID,userID) key → wake channel
	stop   chan struct{}
}

// dispKey composes the per-(agent,reviewer) consumer key. The "user" dimension
// here is the task's REVIEWER (COALESCE(reviewer_id, user_id)) — the member
// whose runtime runs the task — not its creator. One consumer per reviewer
// claims the todos they review for the agent and runs them on the reviewer's
// runtime, with concurrency gated per (agent,reviewer). Self-review (reviewer ==
// creator, the default) is just the common case.
func dispKey(agentID, userID string) string { return agentID + "\x00" + userID }

func newDispatcher(conn *sql.DB, hub *daemonws.Hub, dialect db.Dialect) *dispatcher {
	return &dispatcher{
		db:      conn,
		hub:     hub,
		dialect: dialect,
		notify:  map[string]chan struct{}{},
		stop:    make(chan struct{}),
	}
}

// Notify wakes the consumer for agentID. Starts the consumer goroutine
// on first call. Non-blocking: a pending wake is coalesced into one.
//
// The send happens under d.mu so consume's cleanup (which also takes
// the lock before deleting the map entry) can't race with us between
// the map lookup and the channel send — closing under us would be a
// panic.
func (d *dispatcher) Notify(agentID, userID string) {
	if agentID == "" || userID == "" {
		return
	}
	key := dispKey(agentID, userID)
	d.mu.Lock()
	defer d.mu.Unlock()
	ch, ok := d.notify[key]
	if !ok {
		ch = make(chan struct{}, 1)
		d.notify[key] = ch
		go d.consume(agentID, userID, ch)
	}
	select {
	case ch <- struct{}{}:
	default: // already a pending wake; coalesce
	}
}

// NotifyAgentGone wakes every consumer for an agent (across all users) so they
// notice the agent row is gone and tear down. Called on agent delete.
func (d *dispatcher) NotifyAgentGone(agentID string) {
	prefix := agentID + "\x00"
	d.mu.Lock()
	defer d.mu.Unlock()
	for key, ch := range d.notify {
		if strings.HasPrefix(key, prefix) {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

// consume is the per-agent loop. Wakes on Notify, fills up to
// max_concurrent slots, then sleeps again. Every terminal task event
// re-notifies us, so we don't need a polling fallback.
//
// When dispatchOne reports the agent has been deleted, consume removes
// its own entry from d.notify under the lock and exits.
func (d *dispatcher) consume(agentID, userID string, wake chan struct{}) {
	key := dispKey(agentID, userID)
	for {
		select {
		case <-d.stop:
			return
		case <-wake:
		}
		// Drain back-to-back wakes so we don't churn.
		drained := false
		for !drained {
			select {
			case <-wake:
			default:
				drained = true
			}
		}
		// Dispatch as many tasks as capacity allows.
		for {
			dispatched, exit := d.dispatchOne(agentID, userID)
			if exit {
				d.mu.Lock()
				if cur, ok := d.notify[key]; ok && cur == wake {
					delete(d.notify, key)
				}
				d.mu.Unlock()
				return
			}
			if !dispatched {
				break
			}
		}
	}
}

// dispatchOne tries to claim and launch one todo that userID (the REVIEWER)
// reviews for agentID. Agent config (capabilities, description, sandbox,
// max_concurrent) comes from the agent row — which may belong to a different
// user (public agent) or to the task's creator — but the task is claimed by its
// reviewer and runs on the reviewer's runtime. Returns (dispatched, exit):
// exit=true when the agent has been deleted.
func (d *dispatcher) dispatchOne(agentID, userID string) (dispatched bool, exit bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	agent, ok, err := d.loadAgent(ctx, agentID)
	if err != nil {
		slog.Warn("dispatcher: load agent", "agent", agentID, "err", err)
		return false, false
	}
	if !ok {
		return false, true
	}

	// Don't claim a task if this user has no online runtime to run it on —
	// leave it in `todo`. notifyTodosForRuntime re-wakes us when their daemon
	// registers. (A per-task runtime override can't make a runtime online,
	// so a pre-claim check with no override is sufficient.)
	if pickOnlineRuntime(ctx, d.db, userID, agent.preferredRuntimeID, "", agent.harness, d.runtimeHasHarness(agent.harness)) == "" {
		return false, false
	}

	claimed, err := d.claimNextTodo(ctx, userID, agent.id)
	if err != nil {
		slog.Warn("dispatcher: claim", "agent", agentID, "user", userID, "err", err)
		return false, false
	}
	if claimed == nil {
		return false, false // no work or at capacity
	}

	// Now that we know the task (and its per-task runtime override), pick the
	// runtime for real. A lost race (last runtime went offline between the
	// pre-check and here) rolls the claim back.
	runtimeID := pickOnlineRuntime(ctx, d.db, userID, agent.preferredRuntimeID, claimed.chosenRuntime, agent.harness, d.runtimeHasHarness(agent.harness))
	if runtimeID == "" {
		d.revertClaim(claimed.id, userID)
		return false, false
	}
	// Persist the chosen runtime so chat/retry land on the same one (and so
	// the next dispatch's per-task override reflects this choice).
	_, _ = d.db.ExecContext(ctx,
		`UPDATE tasks SET chosen_runtime_id=? WHERE id=?`, runtimeID, claimed.id)

	prompt := claimed.title
	if claimed.description != "" {
		prompt = claimed.title + "\n\n" + claimed.description
	}

	d.hub.BroadcastTaskUpdate(userID, claimed.id)

	sandbox := agent.sandbox
	// Drain any attachments uploaded while the task sat in todo; the daemon
	// writes them into the workspace before the CLI starts.
	atts, attIDs, aErr := pendingAttachments(ctx, d.db, taskAttachmentQueue, claimed.id)
	if aErr != nil {
		slog.Warn("dispatcher: load pending attachments", "task", claimed.id, "err", aErr)
		atts, attIDs = nil, nil
	}
	err = d.hub.SendToRuntime(ctx, runtimeID, protocol.TypeRunTask, protocol.RunTask{
		TaskID:                    claimed.id,
		AgentID:                   agent.id,
		Capabilities:              agent.capabilities,
		CapabilityMarketplaceURLs: marketplaceURLsForCapabilities(ctx, d.db, agent.userID, agent.capabilities),
		AgentDescription:          agent.description,
		Prompt:                    prompt,
		Sandbox:                   &sandbox,
		Model:                     agent.model,
		Harness:                   agent.harness,
		Attachments:               atts,
	})
	if err == nil {
		markAttachmentsDelivered(ctx, d.db, taskAttachmentQueue, attIDs)
		return true, false
	}

	// Dispatch failed — roll the claim back so it can be retried when
	// the runtime comes back.
	level := slog.LevelWarn
	if errors.Is(err, daemonws.ErrRuntimeOffline) {
		level = slog.LevelInfo
	}
	slog.Log(ctx, level, "dispatcher: send run_task failed; reverting",
		"agent", agentID, "task", claimed.id, "err", err)
	_, _ = d.db.ExecContext(context.Background(), `
		UPDATE tasks
		SET status='todo', started_at=NULL,
		    updated_at=?
		WHERE id=? AND status='running'`, db.NowISO(), claimed.id)
	d.hub.BroadcastTaskUpdate(userID, claimed.id)
	return false, false
}

// revertClaim flips a just-claimed task back to `todo` so it can be retried
// on the next wake (e.g. when a runtime registers). Mirrors the send-failure
// rollback at the end of dispatchOne.
func (d *dispatcher) revertClaim(taskID, userID string) {
	_, _ = d.db.ExecContext(context.Background(), `
		UPDATE tasks SET status='todo', started_at=NULL, updated_at=?
		WHERE id=? AND status='running'`, db.NowISO(), taskID)
	d.hub.BroadcastTaskUpdate(userID, taskID)
}

type claimedTask struct {
	id            string
	title         string
	description   string
	chosenRuntime string // per-task runtime override (chosen_runtime_id), "" if none
}

// priorityOrderBy ranks todos high→medium→low→(everything else), then FIFO by
// created_at. Shared by both dialect paths in claimNextTodo.
const priorityOrderBy = `
	ORDER BY
	  CASE COALESCE(priority,'')
	    WHEN 'high'   THEN 1
	    WHEN 'medium' THEN 2
	    WHEN 'low'    THEN 3
	    ELSE 4
	  END,
	  created_at
	LIMIT 1`

// claimNextTodo atomically picks the highest-priority todo for an agent
// and flips it to running, gated on the agent not exceeding its
// max_concurrent capacity. Returns nil if there's nothing to do or the
// agent is at capacity.
func (d *dispatcher) claimNextTodo(ctx context.Context, userID, agentID string) (*claimedTask, error) {
	if d.dialect == db.MySQL {
		return d.claimNextTodoMySQL(ctx, userID, agentID)
	}
	// SQLite: one statement. SQLite serializes writers, so the SELECT
	// subquery and the capacity guard see a consistent snapshot.
	now := db.NowISO()
	row := d.db.QueryRowContext(
		ctx, `
		UPDATE tasks
		SET status='running',
		    started_at=?,
		    updated_at=?,
		    finished_at=NULL,
		    conclusion=NULL
		WHERE id = (
		  SELECT id FROM tasks
		  WHERE COALESCE(reviewer_id, user_id) = ?
		    AND assigned_agent_id = ?
		    AND status = 'todo'
		    AND auto_start = 1`+priorityOrderBy+`
		)
		AND (
		  SELECT COUNT(*) FROM tasks
		  WHERE assigned_agent_id = ? AND COALESCE(reviewer_id, user_id) = ? AND status = 'running'
		) < (
		  SELECT COALESCE(max_concurrent, 1) FROM agents WHERE id = ?
		)
		RETURNING id, title, COALESCE(description,''), COALESCE(chosen_runtime_id,'')`,
		now, now, userID, agentID, agentID, userID, agentID,
	)
	var c claimedTask
	if err := row.Scan(&c.id, &c.title, &c.description, &c.chosenRuntime); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &c, nil
}

// claimNextTodoMySQL is the MySQL equivalent: MySQL has no UPDATE ... RETURNING,
// so we run the capacity guard, pick the candidate with SELECT ... FOR UPDATE
// (row lock prevents a concurrent claim of the same todo), then UPDATE — all in
// one transaction.
func (d *dispatcher) claimNextTodoMySQL(ctx context.Context, userID, agentID string) (*claimedTask, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	var running, maxc int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tasks WHERE assigned_agent_id = ? AND COALESCE(reviewer_id, user_id) = ? AND status = 'running'`,
		agentID, userID).Scan(&running); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(max_concurrent, 1) FROM agents WHERE id = ?`,
		agentID).Scan(&maxc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil // agent gone
		}
		return nil, err
	}
	if running >= maxc {
		return nil, nil // at capacity
	}

	var c claimedTask
	err = tx.QueryRowContext(ctx, `
		SELECT id, title, COALESCE(description,''), COALESCE(chosen_runtime_id,'') FROM tasks
		WHERE COALESCE(reviewer_id, user_id) = ?
		  AND assigned_agent_id = ?
		  AND status = 'todo'
		  AND auto_start = 1`+priorityOrderBy+`
		FOR UPDATE`,
		userID, agentID).Scan(&c.id, &c.title, &c.description, &c.chosenRuntime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil // nothing to do
	}
	if err != nil {
		return nil, err
	}

	now := db.NowISO()
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks
		SET status='running', started_at=?, updated_at=?, finished_at=NULL, conclusion=NULL
		WHERE id = ?`, now, now, c.id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &c, nil
}

type dispatchAgent struct {
	id                 string
	userID             string
	preferredRuntimeID string
	capabilities       []string
	description        string
	sandbox            bool
	model              string
	harness            string
}

func (d *dispatcher) loadAgent(ctx context.Context, agentID string) (dispatchAgent, bool, error) {
	var a dispatchAgent
	var sandboxInt int
	var prefRT, desc sql.NullString
	var capsJSON string
	var modelNull sql.NullString
	var harnessStr string
	err := d.db.QueryRowContext(
		ctx, `
		SELECT id, user_id, preferred_runtime_id, capabilities, description, sandbox, model, harness
		FROM agents WHERE id = ?`, agentID,
	).Scan(&a.id, &a.userID, &prefRT, &capsJSON, &desc, &sandboxInt, &modelNull, &harnessStr)
	if errors.Is(err, sql.ErrNoRows) {
		return a, false, nil
	}
	if err != nil {
		return a, false, err
	}
	a.preferredRuntimeID = prefRT.String
	a.capabilities = parseCapabilities(capsJSON)
	a.description = desc.String
	a.sandbox = sandboxInt == 1
	a.model = modelNull.String
	a.harness = protocol.NormalizeHarness(harnessStr)
	return a, true, nil
}

// pickOnlineRuntime selects an online runtime for the user to run a task on.
// Priority: the task's per-task override (chosen_runtime_id) if online, then
// the agent's preferred runtime if online, then the most-recently-seen online
// runtime. Returns "" when the user has no online runtime. Shared by the
// dispatcher (auto-dispatch) and the chat/retry handlers (manual dispatch).
//
// hasHarness, when non-nil, is applied only for non-claude harnesses. A
// candidate that fails the check is skipped (falls through to the next tier)
// rather than hard-failing. Passing nil disables filtering (legacy behaviour
// for old daemons that predate multi-kind probing).
func pickOnlineRuntime(ctx context.Context, db *sql.DB, userID, preferredRuntimeID, taskRuntimeID, harness string, hasHarness func(runtimeID string) bool) string {
	rows, err := db.QueryContext(ctx, `
		SELECT id FROM runtimes
		WHERE user_id = ? AND status = 'online'
		ORDER BY last_seen_at DESC`, userID)
	if err != nil {
		slog.Warn("dispatcher: list online runtimes", "user", userID, "err", err)
		return ""
	}
	defer func() { _ = rows.Close() }()
	online := map[string]bool{}
	var ordered []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && id != "" {
			online[id] = true
			ordered = append(ordered, id)
		}
	}

	// eligible reports whether runtimeID passes the harness filter. When
	// harness is claude (or empty) or hasHarness is nil, all online runtimes
	// are eligible (preserves legacy behaviour).
	eligible := func(runtimeID string) bool {
		if protocol.NormalizeHarness(harness) == protocol.HarnessClaude || hasHarness == nil {
			return true
		}
		return hasHarness(runtimeID)
	}

	if taskRuntimeID != "" && online[taskRuntimeID] && eligible(taskRuntimeID) {
		return taskRuntimeID
	}
	if preferredRuntimeID != "" && online[preferredRuntimeID] && eligible(preferredRuntimeID) {
		return preferredRuntimeID
	}
	for _, id := range ordered {
		if eligible(id) {
			return id
		}
	}
	return ""
}

// runtimeHarnessFilter returns a predicate that checks whether a runtime's live
// capability snapshot includes the given harness kind. Returns nil when harness
// is claude (no-filter) or when hub is nil (tests without a hub).
func runtimeHarnessFilter(hub *daemonws.Hub, harness string) func(runtimeID string) bool {
	if protocol.NormalizeHarness(harness) == protocol.HarnessClaude {
		return nil
	}
	if hub == nil {
		return nil
	}
	return func(runtimeID string) bool {
		caps, online := hub.LiveRuntimeInfo(runtimeID)
		if !online {
			return false
		}
		for _, c := range caps {
			if protocol.NormalizeHarness(c.Kind) == harness {
				return true
			}
		}
		return false
	}
}

// runtimeHasHarness returns a predicate that checks whether a runtime's live
// capability snapshot includes the given harness kind. Both dispatcher and Server
// methods delegate to runtimeHarnessFilter to share one implementation.
func (d *dispatcher) runtimeHasHarness(harness string) func(runtimeID string) bool {
	return runtimeHarnessFilter(d.hub, harness)
}

// runtimeHasHarness returns a predicate that checks whether a runtime's live
// capability snapshot includes the given harness kind. Both dispatcher and Server
// methods delegate to runtimeHarnessFilter to share one implementation.
func (s *Server) runtimeHasHarness(harness string) func(runtimeID string) bool {
	return runtimeHarnessFilter(s.hub, harness)
}
