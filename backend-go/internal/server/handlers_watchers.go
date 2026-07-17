package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/internal/watcher"
)

type watcherDTO struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Source      string `json:"source"`
	Query       string `json:"query"`
	IntervalSec int    `json:"interval_sec"`
	AgentID     string `json:"agent_id,omitempty"`
	TitleTmpl   string `json:"title_tmpl"`
	PromptTmpl  string `json:"prompt_tmpl"`
	AutoStart   bool   `json:"auto_start"`
	Enabled     bool   `json:"enabled"`
	Cursor      string `json:"cursor,omitempty"`
	LastRunAt   string `json:"last_run_at,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	// Reviewer copied onto every imported task: the member whose runtime runs
	// the task and who reviews it. Empty means the watcher owner (self-review).
	ReviewerID string `json:"reviewer_id,omitempty"`
}

type createWatcherReq struct {
	Name        string `json:"name"`
	Source      string `json:"source"`
	Query       string `json:"query"`
	IntervalSec int    `json:"interval_sec"`
	AgentID     string `json:"agent_id"`
	TitleTmpl   string `json:"title_tmpl"`
	PromptTmpl  string `json:"prompt_tmpl"`
	AutoStart   bool   `json:"auto_start"`
	ReviewerID  string `json:"reviewer_id"`
}

// updateWatcherReq uses pointer fields so PATCH can distinguish
// "absent" from "zero value" — flipping enabled to false must work,
// and so must clearing the agent assignment.
type updateWatcherReq struct {
	Name        *string `json:"name"`
	Query       *string `json:"query"`
	IntervalSec *int    `json:"interval_sec"`
	AgentID     *string `json:"agent_id"`
	TitleTmpl   *string `json:"title_tmpl"`
	PromptTmpl  *string `json:"prompt_tmpl"`
	AutoStart   *bool   `json:"auto_start"`
	Enabled     *bool   `json:"enabled"`
	ReviewerID  *string `json:"reviewer_id"` // present = change the reviewer ("" → owner)
}

const (
	minInterval     = 30
	defaultInterval = 300
	maxNameLen      = 200
	maxTmplLen      = 4000
	maxQueryLen     = 4000
)

// requireWatcherAdmin gates the watcher (auto-import) mutation endpoints on the
// admin account. Auto-import is a single shared pipeline: letting every member
// run their own broad watcher is exactly what made the same tickets get pulled
// and run by several people. Reads (list/sources) are open to any signed-in
// member — they can see the shared config but not change it.
func requireWatcherAdmin(w http.ResponseWriter, u *auth.User) bool {
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return false
	}
	if !u.IsAdmin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "message": "admin only"})
		return false
	}
	return true
}

func (s *Server) handleListWatchers(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	// Watchers are a single team-wide pipeline (all admin-owned), so every
	// member sees the same global list read-only; only the admin can mutate.
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, name, source, query, interval_sec, agent_id,
		       title_tmpl, prompt_tmpl, auto_start, enabled,
		       last_cursor, last_run_at, last_error, created_at, updated_at, reviewer_id
		FROM watchers ORDER BY created_at DESC`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_watchers"})
		return
	}
	defer func() { _ = rows.Close() }()

	out := []watcherDTO{}
	for rows.Next() {
		var (
			d                                             watcherDTO
			agentID, cursor, lastRun, lastErr, reviewerID sql.NullString
			autoStart, enabled                            int
		)
		if err := rows.Scan(&d.ID, &d.Name, &d.Source, &d.Query, &d.IntervalSec,
			&agentID, &d.TitleTmpl, &d.PromptTmpl, &autoStart, &enabled,
			&cursor, &lastRun, &lastErr, &d.CreatedAt, &d.UpdatedAt, &reviewerID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan_watcher"})
			return
		}
		d.AgentID = agentID.String
		d.Cursor = cursor.String
		d.LastRunAt = lastRun.String
		d.LastError = lastErr.String
		d.AutoStart = autoStart != 0
		d.Enabled = enabled != 0
		d.ReviewerID = reviewerID.String
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleListWatcherSources returns the registered adapter keys so the
// UI can build its source dropdown without hard-coding the list.
func (s *Server) handleListWatcherSources(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	writeJSON(w, http.StatusOK, watcher.Keys())
}

func (s *Server) handleCreateWatcher(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if !requireWatcherAdmin(w, u) {
		return
	}
	var req createWatcherReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}
	if msg := validateWatcherCommon(req.Name, req.Source, req.Query, req.IntervalSec, req.TitleTmpl, req.PromptTmpl); msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	if req.AgentID != "" && !s.userCanUseAgent(r.Context(), u.ID, req.AgentID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "agent_not_found"})
		return
	}
	// Reviewer is optional. When set it pins every imported task to that
	// member (e.g. PCT-style tickets that carry no Jira assignee). When left
	// empty, imports route by the ticket's Jira assignee and park in todo when
	// no local user matches — so empty is stored as NULL, not the owner.
	reviewerID := strings.TrimSpace(req.ReviewerID)
	if reviewerID != "" && !userExists(r.Context(), s.db, reviewerID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_reviewer"})
		return
	}
	// A pinned reviewer must be able to use the agent, else every import for
	// this watcher would stall (see handleCreateTask). The assignee-routing
	// case can't be checked here — the reviewer isn't known until import.
	if req.AgentID != "" && reviewerID != "" && !s.userCanUseAgent(r.Context(), reviewerID, req.AgentID) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "agent_not_usable_by_reviewer"})
		return
	}
	var reviewerArg any
	if reviewerID != "" {
		reviewerArg = reviewerID
	}
	if req.IntervalSec == 0 {
		req.IntervalSec = defaultInterval
	}
	id := uuid.NewString()
	var agentArg any
	if req.AgentID != "" {
		agentArg = req.AgentID
	}
	// Per-source defaults make the UI's templateless form usable out of
	// the box. SQL power users can still override via /update.
	titleTmpl := coalesceStr(req.TitleTmpl, defaultTitleTmpl(req.Source))
	promptTmpl := coalesceStr(req.PromptTmpl, defaultPromptTmpl(req.Source))
	_, err := s.db.ExecContext(
		r.Context(), `
		INSERT INTO watchers
			(id, user_id, name, source, query, interval_sec, agent_id,
			 title_tmpl, prompt_tmpl, auto_start, enabled, reviewer_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)`,
		id, u.ID, strings.TrimSpace(req.Name), req.Source, strings.TrimSpace(req.Query),
		req.IntervalSec, agentArg,
		titleTmpl, promptTmpl,
		boolToInt(req.AutoStart), reviewerArg,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "insert_watcher"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

func (s *Server) handleUpdateWatcher(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if !requireWatcherAdmin(w, u) {
		return
	}
	id := chi.URLParam(r, "id")
	if !s.userOwnsWatcher(r.Context(), u.ID, id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "watcher_not_found"})
		return
	}
	var req updateWatcherReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}

	// Build a SET clause from the provided fields. PATCH semantics:
	// omitted = unchanged; explicit "" for agent_id = clear assignment.
	sets := []string{}
	args := []any{}
	// Track effective agent/reviewer so we can re-check their combination below
	// (the reviewer must be able to use the agent — see handleCreateTask).
	var (
		agentProvided, reviewerProvided bool
		agentVal, reviewerVal           string
	)
	if req.Name != nil {
		v := strings.TrimSpace(*req.Name)
		if v == "" || len(v) > maxNameLen {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name_invalid"})
			return
		}
		sets = append(sets, "name = ?")
		args = append(args, v)
	}
	if req.Query != nil {
		v := strings.TrimSpace(*req.Query)
		if v == "" || len(v) > maxQueryLen {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "query_invalid"})
			return
		}
		// A query change invalidates the cursor — the new query may
		// match different items, and feeding the old cursor in could
		// silently exclude them.
		sets = append(sets, "query = ?", "last_cursor = NULL")
		args = append(args, v)
	}
	if req.IntervalSec != nil {
		if *req.IntervalSec < minInterval {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "interval_too_small"})
			return
		}
		sets = append(sets, "interval_sec = ?")
		args = append(args, *req.IntervalSec)
	}
	if req.AgentID != nil {
		if *req.AgentID != "" && !s.userCanUseAgent(r.Context(), u.ID, *req.AgentID) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "agent_not_found"})
			return
		}
		sets = append(sets, "agent_id = ?")
		if *req.AgentID == "" {
			args = append(args, nil)
		} else {
			args = append(args, *req.AgentID)
		}
		agentProvided, agentVal = true, *req.AgentID
	}
	if req.TitleTmpl != nil {
		if len(*req.TitleTmpl) > maxTmplLen {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "title_tmpl_too_long"})
			return
		}
		sets = append(sets, "title_tmpl = ?")
		args = append(args, *req.TitleTmpl)
	}
	if req.PromptTmpl != nil {
		if len(*req.PromptTmpl) > maxTmplLen {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "prompt_tmpl_too_long"})
			return
		}
		sets = append(sets, "prompt_tmpl = ?")
		args = append(args, *req.PromptTmpl)
	}
	if req.AutoStart != nil {
		sets = append(sets, "auto_start = ?")
		args = append(args, boolToInt(*req.AutoStart))
	}
	if req.Enabled != nil {
		sets = append(sets, "enabled = ?")
		args = append(args, boolToInt(*req.Enabled))
	}
	if req.ReviewerID != nil {
		// "" clears the pin → imports route by the Jira assignee (stored NULL);
		// otherwise it must be a real user.
		reviewerID := strings.TrimSpace(*req.ReviewerID)
		if reviewerID != "" && !userExists(r.Context(), s.db, reviewerID) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_reviewer"})
			return
		}
		sets = append(sets, "reviewer_id = ?")
		if reviewerID == "" {
			args = append(args, nil)
		} else {
			args = append(args, reviewerID)
		}
		reviewerProvided, reviewerVal = true, reviewerID
	}
	// If either the agent or the reviewer changed, the resulting pair must still
	// be valid: the reviewer (who runs imported tasks) must be able to use the
	// agent. Fetch the unchanged side from the row to evaluate the combination.
	if agentProvided || reviewerProvided {
		effAgent, effReviewer := agentVal, reviewerVal
		if !agentProvided || !reviewerProvided {
			var curAgent, curReviewer sql.NullString
			_ = s.db.QueryRowContext(r.Context(),
				`SELECT agent_id, reviewer_id FROM watchers WHERE id = ?`, id).Scan(&curAgent, &curReviewer)
			if !agentProvided {
				effAgent = curAgent.String
			}
			if !reviewerProvided {
				effReviewer = curReviewer.String
			}
		}
		// Only a pinned reviewer can be validated here; an empty reviewer means
		// assignee-routing, whose runner isn't known until import time.
		if effAgent != "" && effReviewer != "" && !s.userCanUseAgent(r.Context(), effReviewer, effAgent) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "agent_not_usable_by_reviewer"})
			return
		}
	}
	if len(sets) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no_fields"})
		return
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, db.NowISO(), id)
	if _, err := s.db.ExecContext(r.Context(),
		"UPDATE watchers SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update_watcher"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteWatcher(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if !requireWatcherAdmin(w, u) {
		return
	}
	id := chi.URLParam(r, "id")
	res, err := s.db.ExecContext(r.Context(),
		`DELETE FROM watchers WHERE id = ? AND user_id = ?`, id, u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete_watcher"})
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "watcher_not_found"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRunWatcher resets last_run_at so the next runner tick (≤ 15s)
// fires this watcher immediately. We don't kick the runner directly —
// the existing scheduler covers it within seconds and keeping the
// handler stateless avoids any runner/handler coupling.
func (s *Server) handleRunWatcher(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if !requireWatcherAdmin(w, u) {
		return
	}
	id := chi.URLParam(r, "id")
	res, err := s.db.ExecContext(r.Context(), `
		UPDATE watchers
		SET last_run_at = NULL,
		    updated_at = ?
		WHERE id = ? AND user_id = ?`, db.NowISO(), id, u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "run_watcher"})
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "watcher_not_found"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// validateWatcherCommon returns "" when ok, else an error code string.
func validateWatcherCommon(name, source, query string, interval int, titleTmpl, promptTmpl string) string {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > maxNameLen {
		return "name_invalid"
	}
	if source == "" || watcher.Get(source) == nil {
		return "source_unknown"
	}
	q := strings.TrimSpace(query)
	if q == "" || len(q) > maxQueryLen {
		return "query_invalid"
	}
	if interval != 0 && interval < minInterval {
		return "interval_too_small"
	}
	if len(titleTmpl) > maxTmplLen {
		return "title_tmpl_too_long"
	}
	if len(promptTmpl) > maxTmplLen {
		return "prompt_tmpl_too_long"
	}
	return ""
}

func (s *Server) userOwnsWatcher(ctx context.Context, userID, watcherID string) bool {
	var owner string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id FROM watchers WHERE id = ?`, watcherID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		return false
	}
	return owner == userID
}

func coalesceStr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

// defaultTitleTmpl is per-source so each adapter's natural item shape
// shows up readably in the task list without forcing the user to learn
// Go template syntax in the UI.
func defaultTitleTmpl(source string) string {
	switch source {
	case "github":
		return "[review] {{.external_key}} — {{.title}}"
	case "jira":
		return "{{.external_key}} {{.title}}"
	}
	return "{{.external_key}} {{.title}}"
}

func defaultPromptTmpl(source string) string {
	switch source {
	case "github":
		return "Please review this PR: {{.external_url}}"
	case "jira":
		return "You were mentioned in {{.external_key}}: {{.external_url}}\n\n{{.description}}"
	}
	return ""
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
