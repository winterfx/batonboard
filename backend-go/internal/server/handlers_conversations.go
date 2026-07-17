package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/daemonws"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// errConvNoSessions signals a conversation has no readable Claude sessions to
// build a report from (e.g. no agent ever ran). Not fatal to archiving.
var errConvNoSessions = errors.New("no_sessions")

// Chat mode HTTP surface. A conversation is a free-form, multi-agent thread
// (see migrations/sqlite/018). Each user message @-targets an agent; the turn
// runs on the user's online runtime in the conversation's shared workspace,
// with the agent's own plugins injected session-only (--plugin-dir) and its
// own resumed session. Turns are serialized per conversation by an in-memory
// guard (the server is a singleton — see project_server_is_singleton).

type createConversationReq struct {
	Title         string `json:"title"`
	WorkspacePath string `json:"workspace_path"`
}

type conversationMessageReq struct {
	Content string `json:"content"`
	// TargetAgentIDs are the @-mentioned agents, in mention order. Empty routes
	// to the raw/default agent; one runs directly; several go through the
	// built-in dispatcher which allocates ordered sub-tasks.
	TargetAgentIDs []string `json:"target_agent_ids"`
}

// handleCreateConversation validates the chosen workspace on the user's
// runtime, then inserts the conversation row.
func (s *Server) handleCreateConversation(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	var req createConversationReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	ws := strings.TrimSpace(req.WorkspacePath)
	if ws == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_workspace_path"})
		return
	}

	// Validate (and create if missing) the workspace on the user's online
	// runtime — same daemon RPC the create-agent working_dir flow uses, so the
	// path is confirmed inside the daemon's allowed browse roots.
	runtimeID := pickOnlineRuntime(r.Context(), s.db, u.ID, "", "", protocol.HarnessClaude, nil)
	if runtimeID == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "runtime_offline"})
		return
	}
	var vres protocol.RespValidateDir
	err := s.hub.RPC(r.Context(), runtimeID, protocol.TypeReqValidateDir,
		protocol.ReqValidateDir{Path: ws, Create: true}, &vres)
	switch {
	case errors.Is(err, daemonws.ErrRuntimeOffline):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "runtime_offline"})
		return
	case err != nil:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "rpc_failed", "message": err.Error()})
		return
	}
	if !vres.OK {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "workspace_rejected", "message": vres.Error})
		return
	}
	if vres.Path != "" {
		ws = vres.Path // daemon's cleaned, absolute form
	}

	id := uuid.NewString()
	title := sql.NullString{String: strings.TrimSpace(req.Title)}
	title.Valid = title.String != ""
	_, err = s.db.ExecContext(r.Context(), `
		INSERT INTO conversations (id, user_id, title, workspace_path) VALUES (?, ?, ?, ?)`,
		id, u.ID, title, ws)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

// handleListConversations returns the user's conversations. By default only
// active (un-archived) ones, most-recently active first; ?archived=1 returns the
// archived ones instead, most-recently archived first.
func (s *Server) handleListConversations(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	where, order := `archived_at IS NULL`, `last_active_at DESC`
	if r.URL.Query().Get("archived") == "1" {
		where, order = `archived_at IS NOT NULL`, `archived_at DESC`
	}
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, title, workspace_path, created_at, last_active_at, archived_at,
		       input_tokens, output_tokens, cache_creation_input_tokens,
		       cache_read_input_tokens, cost_usd, run_duration_ms, target_agent_ids
		FROM conversations WHERE user_id = ? AND `+where+` ORDER BY `+order, u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_failed"})
		return
	}
	defer func() { _ = rows.Close() }()
	out := []map[string]any{}
	for rows.Next() {
		var (
			id, ws, createdAt, lastActive string
			title, archivedAt, targetIDs  sql.NullString
			in, outTok, cc, cr, dur       int64
			cost                          float64
		)
		if err := rows.Scan(&id, &title, &ws, &createdAt, &lastActive, &archivedAt, &in, &outTok, &cc, &cr, &cost, &dur, &targetIDs); err != nil {
			continue
		}
		// Whether a batch is in flight right now, so the sidebar can show a
		// running indicator on first load; live flips ride the task_event
		// stream (any conversation event = running, "idle" = stopped).
		running, _ := s.convOrch.inFlight(id)
		out = append(out, map[string]any{
			"id": id, "title": title.String, "workspace_path": ws,
			"created_at": createdAt, "last_active_at": lastActive,
			"archived_at":  archivedAt.String,
			"has_report":   archivedAt.String != "" && s.conversationHasAnyReport(id),
			"running":      running,
			"input_tokens": in, "output_tokens": outTok,
			"cache_creation_input_tokens": cc, "cache_read_input_tokens": cr,
			"cost_usd": cost, "run_duration_ms": dur,
			"target_agent_ids": parseStoredIDList(targetIDs.String),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleArchiveConversation soft-archives a conversation: it stays in the DB
// Archiving is terminal (mirrors task archive): the rich session JSONL is
// cached to disk, then the DB message rows are PURGED — the thread is viewed
// afterwards only via its cached report, not as a live transcript. The
// conversation row + per-agent session map stay (they anchor the report and the
// archived list). Any in-flight batch is stopped first. The conversation_update
// broadcast carries archived_at so dashboards move it out of the active list.
func (s *Server) handleArchiveConversation(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	convID := chi.URLParam(r, "id")
	if !s.userOwnsConversation(r.Context(), u.ID, convID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "conversation_not_found"})
		return
	}
	// Stop a running batch and kill the in-flight turns before archiving.
	s.convOrch.abort(convID)
	s.cancelConversationTurnsEverywhere(r.Context(), u.ID, convID, "")
	// The report fetch below still needs one online runtime to read session
	// JSONLs from (the daemon hosting the workspace).
	rt := pickOnlineRuntime(r.Context(), s.db, u.ID, "", "", protocol.HarnessClaude, nil)

	// Cache the rich session JSONL(s) from the daemon BEFORE we purge messages —
	// same as task archive, so the report renders client-side later even if the
	// daemon goes offline. A conversation fans out over several sessions (the raw
	// session + one per agent), each cached to its own file. If the thread has
	// sessions to read, the daemon must be online (503 otherwise).
	var ws string
	_ = s.db.QueryRowContext(r.Context(),
		`SELECT workspace_path FROM conversations WHERE id = ?`, convID).Scan(&ws)
	if sids := s.conversationSessionIDs(r.Context(), convID); len(sids) > 0 {
		if rt == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"error": "daemon_offline", "message": "daemon is offline; archive requires the daemon online to fetch the session transcript",
			})
			return
		}
		if err := s.cacheConversationReports(r.Context(), convID, ws, rt, sids); err != nil && !errors.Is(err, errConvNoSessions) {
			code, msg, status := classifyArchiveError(err)
			writeJSON(w, status, map[string]string{"error": code, "message": msg})
			return
		}
	}

	// Purge the DB transcript (the cached report is now the record of truth) and
	// stamp archived_at. Non-transactional like task archive: a crash between the
	// two leaves harmless orphan messages, re-archive is rejected as already-done.
	if _, err := s.db.ExecContext(r.Context(),
		`DELETE FROM conversation_messages WHERE conversation_id = ?`, convID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "purge_messages", "message": err.Error()})
		return
	}
	if _, err := s.db.ExecContext(r.Context(),
		`UPDATE conversations SET archived_at = ? WHERE id = ? AND user_id = ?`,
		db.NowISO(), convID, u.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "archive_failed", "message": err.Error()})
		return
	}
	s.hub.BroadcastConversationUpdate(u.ID, convID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "archived"})
}

// conversationReportPath is where ONE session's JSONL is cached at archive
// time. Each agent keeps its own Claude session, so a conversation caches one
// file per session (they're rendered separately — tracecc's CC parser assumes
// a single linear session and can't render several merged). The "conv-" prefix
// avoids colliding with task reports (<task_id>.jsonl) in the same ArchiveDir.
func (s *Server) conversationReportPath(convID, sessionID string) string {
	return filepath.Join(s.cfg.ArchiveDir, "conv-"+convID+"-"+sessionID+".jsonl")
}

// conversationHasAnyReport reports whether at least one session file was cached
// for the conversation.
func (s *Server) conversationHasAnyReport(convID string) bool {
	if s.cfg.ArchiveDir == "" {
		return false
	}
	m, _ := filepath.Glob(filepath.Join(s.cfg.ArchiveDir, "conv-"+convID+"-*.jsonl"))
	return len(m) > 0
}

// conversationSessionIDs returns the Claude session ids a conversation spans,
// most-relevant first: the raw/default agent's session, then each named
// agent's session by recency. Empty/duplicate ids are dropped.
func (s *Server) conversationSessionIDs(ctx context.Context, convID string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	var raw sql.NullString
	_ = s.db.QueryRowContext(ctx,
		`SELECT raw_session_id FROM conversations WHERE id = ?`, convID).Scan(&raw)
	add(raw.String)
	rows, err := s.db.QueryContext(ctx,
		`SELECT session_id FROM conversation_agent_sessions
		 WHERE conversation_id = ? ORDER BY updated_at`, convID)
	if err == nil {
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var sid string
			if rows.Scan(&sid) == nil {
				add(sid)
			}
		}
	}
	return out
}

// cacheConversationReports pulls each session's transcript from the daemon and
// writes each to its own <ArchiveDir>/conv-<conv_id>-<session_id>.jsonl (they're
// rendered separately per agent). A daemon transport error (offline/timeout) is
// fatal; a per-session content error (e.g. session_not_found) is skipped so one
// missing agent doesn't lose the rest. errConvNoSessions if nothing was cached.
func (s *Server) cacheConversationReports(ctx context.Context, convID, workspace, runtimeID string, sessionIDs []string) error {
	if s.cfg.ArchiveDir == "" {
		return errors.New("archive_dir_not_configured")
	}
	cached := 0
	for _, sid := range sessionIDs {
		var resp protocol.RespReadSessionJSONL
		err := s.hub.RPCWithTimeout(ctx, runtimeID, protocol.TypeReqReadSessionJSONL,
			protocol.ReqReadSessionJSONL{SessionID: sid, WorkingDir: workspace}, &resp, 30*time.Second)
		if err != nil {
			return err // transport error — fatal, matches task archive
		}
		if !resp.OK {
			slog.Warn("conversation report: session read failed, skipping",
				"conversation", convID, "session", sid, "err", resp.Error)
			continue
		}
		path := s.conversationReportPath(convID, sid)
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, resp.Content, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		cached++
	}
	if cached == 0 {
		return errConvNoSessions
	}
	return nil
}

// convReportEntry is one selectable report in the manifest: an agent's session
// with a cached JSONL on disk.
type convReportEntry struct {
	SessionID string `json:"session_id"`
	AgentID   string `json:"agent_id,omitempty"`
	AgentName string `json:"agent_name"`
}

// handleListConversationReports returns the manifest of per-agent session
// reports cached for an archived conversation — what the UI lists so the user
// can open each agent's transcript separately. Only entries with a file on
// disk are returned, raw/default agent first, then agents by recency.
func (s *Server) handleListConversationReports(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	convID := chi.URLParam(r, "id")
	var raw sql.NullString
	err := s.db.QueryRowContext(r.Context(),
		`SELECT raw_session_id FROM conversations WHERE id = ? AND user_id = ?`, convID, u.ID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "conversation_not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_failed"})
		return
	}
	out := []convReportEntry{}
	fileExists := func(sid string) bool {
		_, e := os.Stat(s.conversationReportPath(convID, sid))
		return e == nil
	}
	if raw.String != "" && fileExists(raw.String) {
		out = append(out, convReportEntry{SessionID: raw.String, AgentName: "默认助手"})
	}
	rows, qerr := s.db.QueryContext(r.Context(), `
		SELECT cas.session_id, a.id, a.name
		FROM conversation_agent_sessions cas
		JOIN agents a ON a.id = cas.agent_id
		WHERE cas.conversation_id = ?
		ORDER BY cas.updated_at`, convID)
	if qerr == nil {
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var sid, aid, name string
			if rows.Scan(&sid, &aid, &name) == nil && sid != "" && fileExists(sid) {
				out = append(out, convReportEntry{SessionID: sid, AgentID: aid, AgentName: name})
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleViewConversationReport serves one session's cached JSONL (chosen via
// ?session=<id>) so the frontend renders it client-side (same tracecc path as
// task reports). The session id must belong to this conversation — that both
// authorizes access and blocks path traversal. 404s when not archived or the
// file is absent.
func (s *Server) handleViewConversationReport(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	convID := chi.URLParam(r, "id")
	var archivedAt sql.NullString
	err := s.db.QueryRowContext(r.Context(),
		`SELECT archived_at FROM conversations WHERE id = ? AND user_id = ?`, convID, u.ID).Scan(&archivedAt)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "conversation_not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_failed"})
		return
	}
	if archivedAt.String == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_archived"})
		return
	}
	// Validate the requested session belongs to this conversation (authz +
	// path-traversal guard: sid ends up in a file path).
	sid := r.URL.Query().Get("session")
	valid := false
	for _, s := range s.conversationSessionIDs(r.Context(), convID) {
		if s == sid {
			valid = true
			break
		}
	}
	if sid == "" || !valid {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_session"})
		return
	}
	path := s.conversationReportPath(convID, sid)
	if _, err := os.Stat(path); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no_report"})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, path)
}

// handleGetConversation returns one conversation plus its full transcript.
func (s *Server) handleGetConversation(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	id := chi.URLParam(r, "id")
	var (
		ws, createdAt, lastActive string
		title, targetIDs          sql.NullString
	)
	err := s.db.QueryRowContext(
		r.Context(), `
		SELECT title, workspace_path, created_at, last_active_at, target_agent_ids
		FROM conversations WHERE id = ? AND user_id = ?`, id, u.ID,
	).Scan(&title, &ws, &createdAt, &lastActive, &targetIDs)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "conversation_not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_failed"})
		return
	}

	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, role, kind, name, content, meta, target_agent_id, author_agent_id, turn_id, created_at
		FROM conversation_messages WHERE conversation_id = ? ORDER BY created_at`, id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_messages"})
		return
	}
	defer func() { _ = rows.Close() }()
	msgs := []map[string]any{}
	for rows.Next() {
		var (
			mid, role, createdAt                              string
			kind, name, content, meta, target, author, turnID sql.NullString
		)
		if err := rows.Scan(&mid, &role, &kind, &name, &content, &meta, &target, &author, &turnID, &createdAt); err != nil {
			continue
		}
		msgs = append(msgs, map[string]any{
			"id": mid, "role": role, "kind": kind.String, "name": name.String,
			"content": content.String, "meta": meta.String,
			"target_agent_id": target.String, "author_agent_id": author.String,
			"turn_id":    turnID.String,
			"created_at": createdAt,
		})
	}
	// Whether a batch is in flight right now (and whose turns are running), so
	// a client loading mid-batch can show its running state immediately — the
	// streamed events alone can be minutes apart during a long tool call.
	running, runningAgents := s.convOrch.inFlight(id)
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id, "title": title.String, "workspace_path": ws,
		"created_at": createdAt, "last_active_at": lastActive,
		"target_agent_ids":  parseStoredIDList(targetIDs.String),
		"messages":          msgs,
		"running":           running,
		"running_agent_ids": runningAgents,
		// User messages still waiting in the follow-up queue. The client keeps
		// them out of settled history and shows them as pending until their
		// batch starts (see the "promoted" note).
		"queued_message_ids": s.convOrch.queuedMsgIDs(id),
	})
}

// handleSendConversationMessage persists the user message, resolves the target
// agent (explicit @mention, else the last-addressed agent), and dispatches one
// turn on the user's runtime. Serialized per conversation.
func (s *Server) handleSendConversationMessage(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	convID := chi.URLParam(r, "id")
	var ws string
	err := s.db.QueryRowContext(r.Context(),
		`SELECT workspace_path FROM conversations WHERE id = ? AND user_id = ?`, convID, u.ID).Scan(&ws)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "conversation_not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_failed"})
		return
	}

	var req conversationMessageReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_content"})
		return
	}

	// Resolve the @-mentioned agents (any number, in order). Unknown ids are
	// dropped. Zero mentions falls through the sticky-target chain below.
	var agentIDs []string
	for _, id := range req.TargetAgentIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok, err := s.loadAgentForUser(r.Context(), u.ID, id); err == nil && ok {
			agentIDs = append(agentIDs, id)
		}
	}
	// No mentions → the conversation's sticky target (rule 3), else the
	// default chain (rule 4). Still empty → raw agent (rule 5), as before.
	// See docs/design-docs/2026-07-04-chat-default-routing-design.md.
	if len(agentIDs) == 0 {
		agentIDs = s.resolveDefaultConversationTargets(r.Context(), u.ID, convID)
	}

	// Reserve the conversation for this batch (one batch at a time, so agents
	// don't race on the shared workspace). Two escapes: a single-target message
	// whose agent is fully idle in the running batch joins it as a concurrent
	// turn and starts NOW (different agents don't wait on each other); anything
	// else sent mid-batch queues as a follow-up and auto-runs when the batch
	// drains. Only a full queue is refused. The plan is computed asynchronously.
	msgID := uuid.NewString()
	var joinTurnID string
	var joinBatch *convBatch
	if len(agentIDs) == 1 {
		joinTurnID, joinBatch, _ = s.convOrch.joinBatchIfIdle(convID,
			planItem{agentID: agentIDs[0], subtask: content}, uuid.NewString)
	}
	var queuedUp bool
	if joinTurnID == "" {
		var reserved bool
		reserved, queuedUp = s.convOrch.reserveOrEnqueue(convID, followUp{
			userID: u.ID, workspace: ws, msgID: msgID, content: content, agentIDs: agentIDs,
		})
		if !reserved && !queuedUp {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "queue_full"})
			return
		}
	}

	// Persist the user message (no single target — a message may address several
	// agents) and return immediately; planning + the per-agent turns run in the
	// background, streamed over the conversation WS. Pending attachments ride the
	// batch dispatch; their names land in this message's meta for the transcript.
	var msgMeta sql.NullString
	if names := pendingAttachmentMetas(r.Context(), s.db, convAttachmentQueue, convID); len(names) > 0 {
		if b, mErr := json.Marshal(map[string]any{"attachments": names}); mErr == nil {
			msgMeta = sql.NullString{String: string(b), Valid: true}
		}
	}
	_, _ = s.db.ExecContext(r.Context(), `
		INSERT INTO conversation_messages (id, conversation_id, role, kind, content, meta)
		VALUES (?, ?, 'user', 'text', ?, ?)`, msgID, convID, content, msgMeta)
	// Auto-title the conversation from its first message so multiple chats in
	// the same project are distinguishable in the list (only sets when empty).
	_, _ = s.db.ExecContext(r.Context(),
		`UPDATE conversations SET title=?, last_active_at=? WHERE id=? AND (title IS NULL OR title='')`,
		conversationTitleFrom(content), db.NowISO(), convID)
	_, _ = s.db.ExecContext(r.Context(),
		`UPDATE conversations SET last_active_at=? WHERE id=?`, db.NowISO(), convID)
	// Write the resolved target back as the sticky target for the next
	// no-mention message; the conversation_update frame carries it so the
	// composer chip stays in sync.
	if len(agentIDs) > 0 {
		if b, mErr := json.Marshal(agentIDs); mErr == nil {
			_, _ = s.db.ExecContext(r.Context(),
				`UPDATE conversations SET target_agent_ids=? WHERE id=?`, string(b), convID)
		}
	}
	s.hub.BroadcastConversationUpdate(u.ID, convID)

	// A joined turn dispatches immediately as part of the running batch. Any
	// attachments staged since the batch's first dispatch ride along with it.
	if joinTurnID != "" {
		if atts, attIDs, err := pendingAttachments(r.Context(), s.db, convAttachmentQueue, convID); err == nil && len(atts) > 0 {
			s.convOrch.setAttachments(convID, atts, attIDs)
		}
		go s.dispatchConvTurn(context.Background(), convID, joinBatch, msgID,
			planItem{agentID: agentIDs[0], subtask: content}, joinTurnID)
		writeJSON(w, http.StatusOK, map[string]string{"status": "running", "message_id": msgID})
		return
	}

	// A queued follow-up doesn't orchestrate now — startStage promotes it when
	// the running batch drains. Everything above (persist, title, sticky
	// target) applies to it the same as to an immediate message.
	if queuedUp {
		writeJSON(w, http.StatusOK, map[string]string{"status": "queued", "message_id": msgID})
		return
	}

	go s.orchestrateConversation(convID, u.ID, ws, content, agentIDs)

	writeJSON(w, http.StatusOK, map[string]string{"status": "running", "message_id": msgID})
}

// parseStoredIDList decodes a stored JSON id array; nil-safe on empty/garbage.
func parseStoredIDList(s string) []string {
	if s == "" {
		return nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(s), &ids); err != nil {
		return nil
	}
	return ids
}

// resolveDefaultConversationTargets is the no-mention routing chain: the
// conversation's sticky target (last-addressed agents, dropping any that no
// longer resolve), else the user's is_default agent, else their only visible
// agent. Empty means "no determinable target" — the caller falls through to
// the raw agent. The chain deliberately uses only data the SPA also has
// (agents list + conversation row) so the composer chip can predict the same
// answer without a round-trip.
func (s *Server) resolveDefaultConversationTargets(ctx context.Context, userID, convID string) []string {
	// Rule 3: sticky target.
	var stored sql.NullString
	_ = s.db.QueryRowContext(ctx,
		`SELECT target_agent_ids FROM conversations WHERE id=?`, convID).Scan(&stored)
	if stored.String != "" {
		var ids []string
		if err := json.Unmarshal([]byte(stored.String), &ids); err == nil {
			var alive []string
			for _, id := range ids {
				if _, ok, err := s.loadAgentForUser(ctx, userID, id); err == nil && ok {
					alive = append(alive, id)
				}
			}
			if len(alive) > 0 {
				return alive
			}
		}
	}
	// Rule 4: default chain — is_default, else the only visible agent.
	var id string
	err := s.db.QueryRowContext(ctx, `
		SELECT id FROM agents WHERE user_id=? AND is_default=1 LIMIT 1`, userID).Scan(&id)
	if err == nil && id != "" {
		return []string{id}
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM agents WHERE user_id=? OR visibility='public' LIMIT 2`, userID)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var visible []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err == nil {
			visible = append(visible, v)
		}
	}
	if len(visible) == 1 {
		return visible
	}
	return nil // rule 5: raw agent
}

// cancelConversationTurnsEverywhere tells EVERY online runtime of the user to
// kill the conversation's in-flight turns (agentID "" = all of them, set =
// only that agent's). Dispatch picks a runtime per turn (agent preferred
// runtime, harness filter), so a batch can span runtimes —
// re-picking a single runtime here could miss the daemon actually running the
// work and the turn would keep going after Stop. The frame is idempotent on
// daemons with nothing running for this conversation.
func (s *Server) cancelConversationTurnsEverywhere(ctx context.Context, userID, convID, agentID string) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM runtimes WHERE user_id = ? AND status = 'online'`, userID)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil || id == "" {
			continue
		}
		_ = s.hub.SendToRuntime(ctx, id, protocol.TypeCancelConversationTurn,
			protocol.CancelConversationTurn{ConversationID: convID, AgentID: agentID})
	}
}

// handleCancelConversation aborts in-flight work. No body (or no agent_id) =
// stop the whole conversation: the batch and its follow-up queue are dropped
// and every turn is killed. With agent_id = an agent-scoped stop: only that
// agent's in-flight turn is killed and its planned future stages are removed;
// the rest of the batch keeps running (the killed turn's terminal event
// advances the stage barrier as usual).
func (s *Server) handleCancelConversation(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	convID := chi.URLParam(r, "id")
	if !s.userOwnsConversation(r.Context(), u.ID, convID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "conversation_not_found"})
		return
	}
	var req struct {
		AgentID string `json:"agent_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req) // empty body = whole-conversation stop
	if req.AgentID != "" {
		s.convOrch.dropAgentStages(convID, req.AgentID)
		s.cancelConversationTurnsEverywhere(r.Context(), u.ID, convID, req.AgentID)
		writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled", "agent_id": req.AgentID})
		return
	}
	// Drop any queued turns so a cancelled batch doesn't keep fanning out, then
	// tell the daemons to kill the in-flight turns.
	s.convOrch.abort(convID)
	s.cancelConversationTurnsEverywhere(r.Context(), u.ID, convID, "")
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

// handleDeleteConversation removes a conversation and everything under it. The
// conversation_messages and conversation_agent_sessions FKs are ON DELETE
// CASCADE, so deleting the conversation row wipes its transcript and per-agent
// sessions in one shot. Any in-flight batch is aborted and the running turn
// cancelled on the daemon first.
func (s *Server) handleDeleteConversation(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	convID := chi.URLParam(r, "id")
	if !s.userOwnsConversation(r.Context(), u.ID, convID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "conversation_not_found"})
		return
	}
	// Stop a running batch and kill the in-flight turns before tearing down.
	s.convOrch.abort(convID)
	s.cancelConversationTurnsEverywhere(r.Context(), u.ID, convID, "")
	if _, err := s.db.ExecContext(r.Context(),
		`DELETE FROM conversations WHERE id = ? AND user_id = ?`, convID, u.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete_failed", "message": err.Error()})
		return
	}
	s.hub.BroadcastConversationDelete(u.ID, convID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// handlePickDirectory opens the OS-native folder picker (desktop build only)
// and returns the chosen absolute path. {"path":""} means the user cancelled;
// {"available":false} means no native picker is wired (e.g. headless/browser
// run) so the client should fall back to the in-app directory browser.
func (s *Server) handlePickDirectory(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	if s.nativeDirPicker == nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false})
		return
	}
	path, err := s.nativeDirPicker(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "picker_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "path": path})
}

// conversationTitleFrom derives a short conversation title from its first
// message: drop a leading run of @mentions, then take the first ~60 runes.
func conversationTitleFrom(content string) string {
	t := strings.TrimSpace(content)
	for strings.HasPrefix(t, "@") {
		i := strings.IndexAny(t, " \t\n")
		if i < 0 {
			t = ""
			break
		}
		t = strings.TrimSpace(t[i+1:])
	}
	if t == "" {
		t = strings.TrimSpace(content)
	}
	if r := []rune(t); len(r) > 60 {
		t = string(r[:60]) + "…"
	}
	return t
}

func (s *Server) userOwnsConversation(ctx context.Context, userID, convID string) bool {
	var n int
	_ = s.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM conversations WHERE id = ? AND user_id = ?`, convID, userID).Scan(&n)
	return n > 0
}
