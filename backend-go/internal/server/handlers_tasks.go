package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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

type taskDTO struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Type is a free-form category set by the public ingest API; empty for
	// UI-created tasks.
	Type            string `json:"type,omitempty"`
	Description     string `json:"description,omitempty"`
	Status          string `json:"status"`
	Priority        string `json:"priority,omitempty"`
	AssignedAgentID string `json:"assigned_agent_id,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	FinishedAt      string `json:"finished_at,omitempty"`
	Conclusion      string `json:"conclusion,omitempty"`
	// WorkspacePath is the per-task workspace the daemon prepared (reported
	// back after dispatch). Used by the SPA's "open in VS Code" deep-link.
	WorkspacePath string `json:"workspace_path,omitempty"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
	ArchivedAt    string `json:"archived_at,omitempty"`
	// Cumulative token usage and cost across all runs/chats of this task,
	// summed from each turn's `result` event. cost_usd is 0 for
	// subscription/OAuth runs where the CLI reports no dollar cost.
	InputTokens              int64   `json:"input_tokens,omitempty"`
	OutputTokens             int64   `json:"output_tokens,omitempty"`
	CacheCreationInputTokens int64   `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int64   `json:"cache_read_input_tokens,omitempty"`
	CostUSD                  float64 `json:"cost_usd,omitempty"`
	// External provenance for tasks imported from an upstream tracker.
	// ExternalURL is server-computed (we own the base URL, not the
	// browser) so the SPA can render a link without knowing the
	// Atlassian domain.
	ExternalSource string `json:"external_source,omitempty"`
	ExternalKey    string `json:"external_key,omitempty"`
	ExternalURL    string `json:"external_url,omitempty"`
	// Owner (creator) identity, populated by the list endpoint (which can
	// return other users' tasks via ?user=).
	UserID    string `json:"user_id,omitempty"`
	UserName  string `json:"user_name,omitempty"`
	UserEmail string `json:"user_email,omitempty"`
	// Reviewer identity: the member whose runtime runs the task and who acts
	// on it. The SPA compares reviewer_id (falling back to user_id) against
	// the session user to decide whether a card is editable. Falls back to the
	// creator when unset (e.g. the reviewer account was deleted).
	ReviewerID    string `json:"reviewer_id,omitempty"`
	ReviewerName  string `json:"reviewer_name,omitempty"`
	ReviewerEmail string `json:"reviewer_email,omitempty"`
}

type archivedTaskDTO struct {
	taskDTO
	HasReport bool `json:"has_report"`
}

type messageDTO struct {
	ID        string          `json:"id"`
	TaskID    string          `json:"task_id"`
	Role      string          `json:"role"`
	Kind      string          `json:"kind,omitempty"`
	Name      string          `json:"name,omitempty"`
	Content   string          `json:"content,omitempty"`
	Meta      json.RawMessage `json:"meta,omitempty"`
	CreatedAt string          `json:"created_at"`
}

func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	// A task belongs to its REVIEWER (the member whose runtime runs it and who
	// acts on it); the creator is provenance only. ?user= picks whose review
	// queue to show: absent (or "me") = tasks I review, "all" = everyone's,
	// "<id>" = that member's. Reads are org-wide by design — this is an
	// internal team tool — while every mutation endpoint stays reviewer-scoped,
	// so widening here grants view-only access.
	query := taskSelectSQL + ` WHERE t.archived_at IS NULL`
	args := []any{}
	switch scope := r.URL.Query().Get("user"); scope {
	case "all":
	case "", "me":
		query += ` AND COALESCE(t.reviewer_id, t.user_id) = ?`
		args = append(args, u.ID)
	default:
		query += ` AND COALESCE(t.reviewer_id, t.user_id) = ?`
		args = append(args, scope)
	}
	query += ` ORDER BY t.created_at DESC`
	rows, err := s.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_tasks"})
		return
	}
	defer func() { _ = rows.Close() }()
	out := []taskDTO{}
	for rows.Next() {
		t, err := s.scanTaskDTO(rows)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan_task"})
			return
		}
		out = append(out, t)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleGetTask returns a single non-archived task by id. It powers the
// board's ?task=<id> deep-link, which must open a task even when it's outside
// the caller's review queue (e.g. a teammate shared the link). Reads are
// org-wide by design — same as the list endpoint's ?user=all and the
// transcript reads — while every mutation stays reviewer-scoped.
func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	row := s.db.QueryRowContext(r.Context(), taskSelectSQL+` WHERE t.id = ? AND t.archived_at IS NULL`, taskID)
	t, err := s.scanTaskDTO(row)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task_not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_task"})
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// taskSelectSQL is the shared SELECT + joins behind both the task list and the
// single-task read, so the two endpoints return identical taskDTO shapes. Add
// a WHERE clause and (for lists) ORDER BY before executing.
const taskSelectSQL = `
	SELECT t.id, t.title, t.type, t.description, t.status, t.priority, t.assigned_agent_id,
	       t.started_at, t.finished_at, t.conclusion, t.workspace_path, t.created_at, t.updated_at,
	       t.external_source, t.external_key,
	       t.input_tokens, t.output_tokens, t.cache_creation_input_tokens,
	       t.cache_read_input_tokens, t.cost_usd,
	       t.user_id, u.email, u.name,
	       t.reviewer_id, ru.email, ru.name
	FROM tasks t
	JOIN users u ON u.id = t.user_id
	LEFT JOIN users ru ON ru.id = t.reviewer_id`

// scanTaskDTO reads one row produced by taskSelectSQL into a taskDTO. It works
// for both *sql.Row (single read) and *sql.Rows (list iteration) via the Scan
// method they share.
func (s *Server) scanTaskDTO(sc interface{ Scan(...any) error }) (taskDTO, error) {
	var (
		t          taskDTO
		typ        sql.NullString
		desc       sql.NullString
		priority   sql.NullString
		agentID    sql.NullString
		startedAt  sql.NullString
		finishedAt sql.NullString
		conclusion sql.NullString
		wsPath     sql.NullString
		extSource  sql.NullString
		extKey     sql.NullString
		userName   sql.NullString
		reviewerID sql.NullString
		revEmail   sql.NullString
		revName    sql.NullString
	)
	if err := sc.Scan(&t.ID, &t.Title, &typ, &desc, &t.Status, &priority, &agentID,
		&startedAt, &finishedAt, &conclusion, &wsPath, &t.CreatedAt, &t.UpdatedAt,
		&extSource, &extKey,
		&t.InputTokens, &t.OutputTokens, &t.CacheCreationInputTokens,
		&t.CacheReadInputTokens, &t.CostUSD,
		&t.UserID, &t.UserEmail, &userName,
		&reviewerID, &revEmail, &revName); err != nil {
		return t, err
	}
	t.Type = typ.String
	t.Description = desc.String
	t.Priority = priority.String
	t.AssignedAgentID = agentID.String
	t.StartedAt = startedAt.String
	t.FinishedAt = finishedAt.String
	t.Conclusion = conclusion.String
	t.WorkspacePath = wsPath.String
	t.ExternalSource = extSource.String
	t.ExternalKey = extKey.String
	t.ExternalURL = s.externalURL(extSource.String, extKey.String)
	t.UserName = userName.String
	t.ReviewerID = reviewerID.String
	t.ReviewerEmail = revEmail.String
	t.ReviewerName = revName.String
	return t, nil
}

// externalURL returns a clickable upstream-tracker URL for an imported
// task, or "" if the task is locally-authored or we don't have the base
// URL configured. Only Jira is supported today; extending to other
// providers means a new branch here.
func (s *Server) externalURL(source, key string) string {
	if source == "" || key == "" {
		return ""
	}
	if source == "jira" && s.cfg.JiraBaseURL != "" {
		return s.cfg.JiraBaseURL + "/browse/" + key
	}
	return ""
}

// handleListArchivedTasks returns archived tasks (status='done',
// archived_at IS NOT NULL) for the caller. Each row reports whether
// the on-disk report artifact is available — a stale archive could
// have lost the file, and tasks archived before the messages-snapshot
// fallback existed may never have had one.
func (s *Server) handleListArchivedTasks(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	rows, err := s.db.QueryContext(
		r.Context(), `
		SELECT id, title, description, status, priority, assigned_agent_id,
		       started_at, finished_at, conclusion, created_at, updated_at, archived_at,
		       external_source, external_key,
		       input_tokens, output_tokens, cache_creation_input_tokens,
		       cache_read_input_tokens, cost_usd
		FROM tasks
		WHERE COALESCE(reviewer_id, user_id) = ? AND archived_at IS NOT NULL
		ORDER BY archived_at DESC`, u.ID,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_archived"})
		return
	}
	defer func() { _ = rows.Close() }()
	out := []archivedTaskDTO{}
	for rows.Next() {
		var (
			t          archivedTaskDTO
			desc       sql.NullString
			priority   sql.NullString
			agentID    sql.NullString
			startedAt  sql.NullString
			finishedAt sql.NullString
			conclusion sql.NullString
			archivedAt sql.NullString
			extSource  sql.NullString
			extKey     sql.NullString
		)
		if err := rows.Scan(&t.ID, &t.Title, &desc, &t.Status, &priority, &agentID,
			&startedAt, &finishedAt, &conclusion, &t.CreatedAt, &t.UpdatedAt, &archivedAt,
			&extSource, &extKey,
			&t.InputTokens, &t.OutputTokens, &t.CacheCreationInputTokens,
			&t.CacheReadInputTokens, &t.CostUSD); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan_task"})
			return
		}
		t.Description = desc.String
		t.Priority = priority.String
		t.AssignedAgentID = agentID.String
		t.StartedAt = startedAt.String
		t.FinishedAt = finishedAt.String
		t.Conclusion = conclusion.String
		t.ArchivedAt = archivedAt.String
		t.ExternalSource = extSource.String
		t.ExternalKey = extKey.String
		t.ExternalURL = s.externalURL(extSource.String, extKey.String)
		t.HasReport = s.archiveJSONLExists(t.ID)
		out = append(out, t)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) archiveJSONLPath(taskID string) string {
	return filepath.Join(s.cfg.ArchiveDir, taskID+".jsonl")
}

func (s *Server) archiveJSONLExists(taskID string) bool {
	if s.cfg.ArchiveDir == "" {
		return false
	}
	_, err := os.Stat(s.archiveJSONLPath(taskID))
	return err == nil
}

type createTaskReq struct {
	Title           string `json:"title"`
	Description     string `json:"description"`
	Priority        string `json:"priority"`
	AssignedAgentID string `json:"assigned_agent_id"`
	// ReviewerID is the member whose runtime runs the task and who reviews +
	// acts on it (chat/complete/cancel). Required; defaults to the creator
	// (self-review) when empty. Must be a real user.
	ReviewerID string `json:"reviewer_id"`
	// ToTodo creates the task held in To Do: even with an agent assigned the
	// dispatcher won't claim it until a human starts it. Default false keeps the
	// usual "assign an agent → it runs" behaviour.
	ToTodo bool `json:"to_todo"`
}

var validPriorities = map[string]bool{"": true, "high": true, "medium": true, "low": true}

func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	var req createTaskReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_title"})
		return
	}
	req.Priority = strings.TrimSpace(strings.ToLower(req.Priority))
	if !validPriorities[req.Priority] {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_priority"})
		return
	}
	// A manually created task is always self-reviewed: the creator runs it on
	// their own runtime and acts on it. Cross-member assignment only happens via
	// auto-import (watchers), so any reviewer_id in the request is ignored.
	reviewerID := u.ID
	var assigned sql.NullString
	if req.AssignedAgentID != "" {
		if !s.userCanUseAgent(r.Context(), u.ID, req.AssignedAgentID) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent_not_found"})
			return
		}
		assigned = sql.NullString{String: req.AssignedAgentID, Valid: true}
	}
	var priority sql.NullString
	if req.Priority != "" {
		priority = sql.NullString{String: req.Priority, Valid: true}
	}
	// Hold in To Do when asked: auto_start=0 makes the dispatcher skip it until a
	// human starts it (which flips the flag — see handleStartTask).
	autoStart := 1
	if req.ToTodo {
		autoStart = 0
	}
	id := uuid.NewString()
	_, err := s.db.ExecContext(
		r.Context(), `
		INSERT INTO tasks (id, user_id, title, description, priority, assigned_agent_id, reviewer_id, auto_start)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, u.ID, req.Title, req.Description, priority, assigned, reviewerID, autoStart,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "insert_task", "message": err.Error()})
		return
	}
	// Dispatch runs on the reviewer's runtime, so wake the reviewer's consumer —
	// but not for a held task, which waits in To Do for a manual start.
	if assigned.Valid && !req.ToTodo {
		s.dispatch.Notify(assigned.String, reviewerID)
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// userExists reports whether a user row with id exists.
func userExists(ctx context.Context, db *sql.DB, id string) bool {
	var x string
	err := db.QueryRowContext(ctx, `SELECT id FROM users WHERE id = ?`, id).Scan(&x)
	return err == nil
}

// resolveUser resolves a user reference (either a user id or an email) to a
// user id. Used by the public ingest API, where callers don't know internal
// UUIDs and pass an email instead.
func resolveUser(ctx context.Context, db *sql.DB, ref string) (string, bool) {
	if userExists(ctx, db, ref) {
		return ref, true
	}
	var id string
	err := db.QueryRowContext(ctx,
		`SELECT id FROM users WHERE LOWER(email) = LOWER(?)`, ref).Scan(&id)
	if err != nil {
		return "", false
	}
	return id, true
}

// resolveAgent resolves an agent reference (id or name) to an agent id the
// owner is allowed to use (their own, or a public one). On failure it returns
// an error key: "agent_not_found" (no match) or "ambiguous_agent" (the name
// matches more than one usable agent and none uniquely owned by the caller).
// An owned agent always wins over a public same-named one.
func (s *Server) resolveAgent(ctx context.Context, ownerID, ref string) (string, string) {
	if s.userCanUseAgent(ctx, ownerID, ref) {
		return ref, ""
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, user_id FROM agents WHERE name = ? AND (user_id = ? OR visibility = 'public')`,
		ref, ownerID)
	if err != nil {
		return "", "agent_not_found"
	}
	defer func() { _ = rows.Close() }()
	var owned, all []string
	for rows.Next() {
		var id, uid string
		if err := rows.Scan(&id, &uid); err != nil {
			return "", "agent_not_found"
		}
		all = append(all, id)
		if uid == ownerID {
			owned = append(owned, id)
		}
	}
	switch {
	case len(owned) == 1:
		return owned[0], ""
	case len(owned) > 1:
		return "", "ambiguous_agent"
	case len(all) == 1:
		return all[0], ""
	case len(all) > 1:
		return "", "ambiguous_agent"
	default:
		return "", "agent_not_found"
	}
}

// ingestTaskReq is the public task-ingestion body. Unlike createTaskReq it
// carries no session user: the reviewer (resolved from email or id) becomes
// both the task owner and reviewer. `type` doubles as the card title and
// `content` (any JSON object) is stored verbatim as the description, so the
// dispatched prompt is "<type>\n\n<content json>".
type ingestTaskReq struct {
	Type     string          `json:"type"`
	Content  json.RawMessage `json:"content"`
	Agent    string          `json:"agent"`    // name or id
	Reviewer string          `json:"reviewer"` // email or id
	Priority string          `json:"priority"`
}

// handleIngestTask is the UNAUTHENTICATED public endpoint any upstream system
// can POST to so a task lands on the board and — since an agent is required —
// auto-dispatches on the reviewer's runtime. See the plan's security note: no
// auth means anyone who can reach the server can create tasks and trigger real
// agent runs; gate this behind an API key before exposing it publicly.
func (s *Server) handleIngestTask(w http.ResponseWriter, r *http.Request) {
	var req ingestTaskReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	// `type` is required. It's stored verbatim in tasks.type; the card title
	// defaults to it but a known type (e.g. "alert") may parse a richer title
	// out of the content below.
	taskType := strings.TrimSpace(req.Type)
	if taskType == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_type"})
		return
	}
	req.Priority = strings.TrimSpace(strings.ToLower(req.Priority))
	if !validPriorities[req.Priority] {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_priority"})
		return
	}
	// content (any JSON value, typically an object) becomes the title +
	// description, which the dispatcher concatenates into the agent prompt.
	// "alert" payloads get a structured headline + markdown brief; everything
	// else falls back to the type as title and the pretty-printed JSON as body.
	title := taskType
	description := ""
	hasContent := len(req.Content) > 0 && string(req.Content) != "null"
	if hasContent && strings.EqualFold(taskType, "alert") {
		if at, ad, ok := buildAlertTask(req.Content); ok {
			title, description = at, ad
		}
	}
	if description == "" && hasContent {
		var buf bytes.Buffer
		if err := json.Indent(&buf, req.Content, "", "  "); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_content"})
			return
		}
		description = buf.String()
	}
	// reviewer is required; it resolves to the task owner AND reviewer.
	reviewerRef := strings.TrimSpace(req.Reviewer)
	if reviewerRef == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_reviewer"})
		return
	}
	ownerID, ok := resolveUser(r.Context(), s.db, reviewerRef)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_reviewer"})
		return
	}
	// agent is required; it resolves (by name or id) within the owner's reach.
	agentRef := strings.TrimSpace(req.Agent)
	if agentRef == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_agent"})
		return
	}
	agentID, errKey := s.resolveAgent(r.Context(), ownerID, agentRef)
	if errKey != "" {
		status := http.StatusNotFound
		if errKey == "ambiguous_agent" {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]string{"error": errKey})
		return
	}
	var priority sql.NullString
	if req.Priority != "" {
		priority = sql.NullString{String: req.Priority, Valid: true}
	}
	id := uuid.NewString()
	_, err := s.db.ExecContext(
		r.Context(), `
		INSERT INTO tasks (id, user_id, type, title, description, priority, assigned_agent_id, reviewer_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, ownerID, taskType, title, description, priority, agentID, ownerID,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "insert_task", "message": err.Error()})
		return
	}
	// Dispatch runs on the reviewer's (== owner's) runtime.
	s.dispatch.Notify(agentID, ownerID)
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// alertPayload is the shape an upstream alerting pipeline POSTs as the `content`
// of a `type:"alert"` ingest. Every field is optional — buildAlertTask only
// requires alert.alert_name to recognise the payload and renders whatever else
// is present.
type alertPayload struct {
	AlertID string `json:"alert_id"`
	Alert   struct {
		AlertName   string `json:"alert_name"`
		AlertTime   string `json:"alert_time"`
		Severity    string `json:"severity"`
		Team        string `json:"team"`
		Source      string `json:"source"`
		Env         string `json:"env"`
		GeoLocation string `json:"geo_location"`
		SopID       string `json:"sop_id"`
	} `json:"alert"`
	ReportURL       string `json:"report_url"`
	AnalysisSummary struct {
		Text              string   `json:"text"`
		ConclusionStatus  string   `json:"conclusion_status"`
		ConclusionActions []string `json:"conclusion_actions"`
	} `json:"analysis_summary"`
	ErrorAnalysis struct {
		TimeSpan     string `json:"time_span"`
		TotalRecords int    `json:"total_records"`
		TotalTraces  int    `json:"total_traces"`
		ClusterCount int    `json:"cluster_count"`
		Issues       []struct {
			Title      string  `json:"title"`
			Count      int     `json:"count"`
			Pct        float64 `json:"pct"`
			TraceCount int     `json:"trace_count"`
		} `json:"issues"`
	} `json:"error_analysis"`
}

// maxAlertIssues caps how many error-analysis issues are rendered into the
// brief so a noisy alert can't blow up the task description / prompt.
const maxAlertIssues = 10

// buildAlertTask parses an alert `content` payload into a task title and a
// markdown description (which becomes the agent prompt). It returns ok=false
// when the payload isn't a recognisable alert (no alert_name), so the caller
// falls back to the generic pretty-printed JSON.
func buildAlertTask(content json.RawMessage) (title, description string, ok bool) {
	var a alertPayload
	if err := json.Unmarshal(content, &a); err != nil {
		return "", "", false
	}
	name := strings.TrimSpace(a.Alert.AlertName)
	if name == "" {
		return "", "", false
	}
	if sev := strings.TrimSpace(a.Alert.Severity); sev != "" {
		title = "[" + strings.ToUpper(sev) + "] " + name
	} else {
		title = name
	}

	var b strings.Builder
	// Metadata line: only the fields that are present.
	meta := []string{}
	add := func(label, val string) {
		if v := strings.TrimSpace(val); v != "" {
			meta = append(meta, "**"+label+":** "+v)
		}
	}
	add("Severity", strings.ToUpper(a.Alert.Severity))
	add("Team", a.Alert.Team)
	add("Env", a.Alert.Env)
	add("Geo", a.Alert.GeoLocation)
	add("Source", a.Alert.Source)
	if len(meta) > 0 {
		b.WriteString(strings.Join(meta, "  |  "))
		b.WriteString("\n")
	}
	if t := strings.TrimSpace(a.Alert.AlertTime); t != "" {
		b.WriteString("**Alert time:** " + t + "\n")
	}

	if s := strings.TrimSpace(a.AnalysisSummary.Text); s != "" {
		b.WriteString("\n## Summary\n" + s + "\n")
	}
	if c := strings.TrimSpace(a.AnalysisSummary.ConclusionStatus); c != "" {
		b.WriteString("\n**Conclusion:** " + c + "\n")
	}
	if len(a.AnalysisSummary.ConclusionActions) > 0 {
		b.WriteString("**Actions:**\n")
		for _, act := range a.AnalysisSummary.ConclusionActions {
			if act = strings.TrimSpace(act); act != "" {
				b.WriteString("- " + act + "\n")
			}
		}
	}

	ea := a.ErrorAnalysis
	if ea.TimeSpan != "" || ea.TotalRecords > 0 || ea.TotalTraces > 0 || len(ea.Issues) > 0 {
		b.WriteString("\n## Error analysis\n")
		if ts := strings.TrimSpace(ea.TimeSpan); ts != "" {
			b.WriteString("**Time span:** " + ts + "\n")
		}
		stats := []string{}
		if ea.TotalRecords > 0 {
			stats = append(stats, fmt.Sprintf("**Records:** %d", ea.TotalRecords))
		}
		if ea.TotalTraces > 0 {
			stats = append(stats, fmt.Sprintf("**Traces:** %d", ea.TotalTraces))
		}
		if ea.ClusterCount > 0 {
			stats = append(stats, fmt.Sprintf("**Clusters:** %d", ea.ClusterCount))
		}
		if len(stats) > 0 {
			b.WriteString(strings.Join(stats, "  |  ") + "\n")
		}
		if len(ea.Issues) > 0 {
			b.WriteString("\n**Top issues:**\n")
			for i, iss := range ea.Issues {
				if i >= maxAlertIssues {
					b.WriteString(fmt.Sprintf("- …and %d more\n", len(ea.Issues)-maxAlertIssues))
					break
				}
				line := fmt.Sprintf("%d. %s", i+1, strings.TrimSpace(iss.Title))
				detail := []string{}
				if iss.Count > 0 {
					detail = append(detail, fmt.Sprintf("%d", iss.Count))
				}
				if iss.Pct > 0 {
					detail = append(detail, fmt.Sprintf("%g%%", iss.Pct))
				}
				if iss.TraceCount > 0 {
					detail = append(detail, fmt.Sprintf("%d traces", iss.TraceCount))
				}
				if len(detail) > 0 {
					line += " — " + strings.Join(detail, ", ")
				}
				b.WriteString(line + "\n")
			}
		}
	}

	links := []string{}
	if u := strings.TrimSpace(a.ReportURL); u != "" {
		links = append(links, "- Report: "+u)
	}
	if s := strings.TrimSpace(a.Alert.SopID); s != "" {
		links = append(links, "- SOP: "+s)
	}
	if id := strings.TrimSpace(a.AlertID); id != "" {
		links = append(links, "- Alert ID: "+id)
	}
	if len(links) > 0 {
		b.WriteString("\n## Links\n" + strings.Join(links, "\n") + "\n")
	}

	return title, strings.TrimSpace(b.String()), true
}

func (s *Server) handleGetTaskMessages(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	// Transcript reads are org-wide (a leader reviewing a teammate's task
	// through the board's member filter); every mutation endpoint stays
	// owner-scoped.
	var one int
	err := s.db.QueryRowContext(r.Context(), `SELECT 1 FROM tasks WHERE id = ?`, taskID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task_not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_task"})
		return
	}
	rows, err := s.db.QueryContext(
		r.Context(), `
		SELECT id, role, kind, name, content, meta, created_at
		FROM messages WHERE task_id = ? ORDER BY created_at`, taskID,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_messages"})
		return
	}
	defer func() { _ = rows.Close() }()
	out := []messageDTO{}
	for rows.Next() {
		var (
			m       messageDTO
			kind    sql.NullString
			name    sql.NullString
			content sql.NullString
			meta    sql.NullString
		)
		if err := rows.Scan(&m.ID, &m.Role, &kind, &name, &content, &meta, &m.CreatedAt); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan_message"})
			return
		}
		m.TaskID = taskID
		m.Kind = kind.String
		m.Name = name.String
		m.Content = content.String
		if meta.Valid && meta.String != "" {
			m.Meta = json.RawMessage(meta.String)
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, out)
}

type startTaskReq struct {
	AgentID string `json:"agent_id"`
}

type agentResolved struct {
	ID                 string
	Name               string
	OwnerUserID        string
	PreferredRuntimeID string
	Capabilities       []string
	Description        string
	Sandbox            bool
	Model              string
	Harness            string
}

// handleStartTask is the manual "kick this todo" endpoint. With the
// per-agent dispatcher in place it no longer flips status itself —
// instead it (optionally) assigns an agent and wakes the dispatcher,
// which serializes the actual flip + run_task dispatch against any
// task already running on that agent. Returns 202 {status:"queued"}
// because the task may sit in the queue if the agent is busy.
func (s *Server) handleStartTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	task, ok, err := s.loadTask(r.Context(), u.ID, taskID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_task", "message": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task_not_found"})
		return
	}
	if !requireReviewer(w, task, u) {
		return
	}
	if task.Status != "todo" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not_todo", "message": task.Status})
		return
	}

	var req startTaskReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	agentID := req.AgentID
	if agentID == "" {
		agentID = task.AssignedAgentID
	}
	if agentID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_agent_id"})
		return
	}
	if !s.userCanUseAgent(r.Context(), u.ID, agentID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent_not_found"})
		return
	}
	// Starting clears any "held in To Do" flag (auto_start=0) so the dispatcher
	// will claim it; also (re)assigns the agent if the caller picked a new one.
	if agentID != task.AssignedAgentID {
		_, err = s.db.ExecContext(r.Context(),
			`UPDATE tasks SET assigned_agent_id=?, auto_start=1, updated_at=? WHERE id=?`,
			agentID, db.NowISO(), taskID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "assign_agent", "message": err.Error()})
			return
		}
		s.hub.BroadcastTaskUpdate(u.ID, taskID)
	} else {
		_, err = s.db.ExecContext(r.Context(),
			`UPDATE tasks SET auto_start=1, updated_at=? WHERE id=? AND auto_start=0`,
			db.NowISO(), taskID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "start_task", "message": err.Error()})
			return
		}
	}
	s.dispatch.Notify(agentID, u.ID)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "queued"})
}

type chatReq struct {
	Content string `json:"content"`
}

// handleChatTask appends a user message to a task in `review` and asks
// the daemon to continue the conversation. The task flips back to
// running until the daemon emits another `done` frame.
func (s *Server) handleChatTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	task, ok, err := s.loadTask(r.Context(), u.ID, taskID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_task", "message": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task_not_found"})
		return
	}
	if !requireReviewer(w, task, u) {
		return
	}
	if task.Status != "review" && task.Status != "done" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not_chattable", "message": task.Status})
		return
	}
	if task.ArchivedAt != "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "archived"})
		return
	}
	if task.AssignedAgentID == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "no_assigned_agent"})
		return
	}

	var req chatReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_content"})
		return
	}

	agent, ok, err := s.loadAgentForUser(r.Context(), u.ID, task.AssignedAgentID)
	if err != nil || !ok {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "agent_missing"})
		return
	}

	// Persist user message, flip running, broadcast, dispatch. Pending
	// attachments ride the dispatch (see sendChatTurn); their names land in
	// this message's meta so the transcript can render chips.
	var msgMeta sql.NullString
	if names := pendingAttachmentMetas(r.Context(), s.db, taskAttachmentQueue, taskID); len(names) > 0 {
		if b, mErr := json.Marshal(map[string]any{"attachments": names}); mErr == nil {
			msgMeta = sql.NullString{String: string(b), Valid: true}
		}
	}
	_, _ = s.db.ExecContext(r.Context(), `
		INSERT INTO messages (id, task_id, role, kind, content, meta) VALUES (?, ?, 'user', 'text', ?, ?)`,
		uuid.NewString(), taskID, content, msgMeta)
	_, err = s.db.ExecContext(r.Context(), `
		UPDATE tasks SET status='running', updated_at=?,
		    finished_at=NULL, conclusion=NULL WHERE id=?`, db.NowISO(), taskID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "flip_running"})
		return
	}
	s.hub.BroadcastTaskUpdate(u.ID, taskID)

	err = s.sendChatTurn(r.Context(), u.ID, &task, agent, content)
	if err != nil {
		_, _ = s.db.ExecContext(context.Background(), `
			UPDATE tasks SET status='review', updated_at=? WHERE id=?`, db.NowISO(), taskID)
		s.hub.BroadcastTaskUpdate(u.ID, taskID)
		switch {
		case errors.Is(err, daemonws.ErrRuntimeOffline):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "runtime_offline"})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "dispatch_failed", "message": err.Error()})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "running"})
}

// handleRetryTask kicks a stuck task back into a fresh `running`
// dispatch. Accepts both `failed` (the agent exited and the done frame
// landed) and `running` (the agent died but the done frame never made
// it back through the WS — common when the daemon crashes between
// emitting an error event and the terminal done event). In the latter
// case we proactively send a Cancel so any zombie process on the
// daemon side gets torn down before we relaunch.
//
// The original prompt is unrecoverable as a literal string (we store
// the agent's events, not the input we fed it), so we re-derive it:
// the most recent user message if there's been any follow-up chat,
// otherwise the task's title+description (same shape the dispatcher
// uses for first launch). When the task captured a session_id before
// dying we pass it as ResumeSessionID so claude `--resume`s instead of
// starting cold — that lets the agent continue with the prior tool
// context after a transient crash.
//
// On dispatch failure we revert to `failed` (not back to the original
// state) so the UI keeps showing the Retry button instead of pinning
// the row in a stuck `running`.
func (s *Server) handleRetryTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	task, ok, err := s.loadTask(r.Context(), u.ID, taskID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_task", "message": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task_not_found"})
		return
	}
	if !requireReviewer(w, task, u) {
		return
	}
	if task.Status != "failed" && task.Status != "running" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not_retryable", "message": task.Status})
		return
	}
	if task.AssignedAgentID == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "no_assigned_agent"})
		return
	}
	agent, ok, err := s.loadAgentForUser(r.Context(), u.ID, task.AssignedAgentID)
	if err != nil || !ok {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "agent_missing"})
		return
	}

	prompt, err := s.resolveRetryPrompt(r.Context(), task)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resolve_prompt", "message": err.Error()})
		return
	}
	if prompt == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "empty_prompt"})
		return
	}

	// If we're retrying a stuck-running task, fire a best-effort Cancel
	// first so the daemon kills any phantom process before we relaunch.
	// Ignore errors: the daemon may already be offline, or the process
	// may already be dead — either way we want to dispatch the retry.
	if task.Status == "running" {
		_ = s.hub.SendToRuntime(r.Context(), task.ChosenRuntimeID, protocol.TypeCancelTask, protocol.CancelTask{TaskID: taskID})
	}

	now := db.NowISO()
	_, err = s.db.ExecContext(r.Context(), `
		UPDATE tasks SET status='running', updated_at=?,
		    started_at=?,
		    finished_at=NULL, conclusion=NULL
		WHERE id=? AND status IN ('failed','running')`, now, now, taskID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "flip_running", "message": err.Error()})
		return
	}
	s.hub.BroadcastTaskUpdate(u.ID, taskID)

	err = s.sendChatTurn(r.Context(), u.ID, &task, agent, prompt)
	if err != nil {
		_, _ = s.db.ExecContext(context.Background(), `
			UPDATE tasks SET status='failed', updated_at=? WHERE id=?`, db.NowISO(), taskID)
		s.hub.BroadcastTaskUpdate(u.ID, taskID)
		switch {
		case errors.Is(err, daemonws.ErrRuntimeOffline):
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "runtime_offline"})
		default:
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "dispatch_failed", "message": err.Error()})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "running"})
}

// resolveRetryPrompt returns the most recent user message for taskID,
// falling back to title+description (the initial-launch prompt shape
// used by the dispatcher) when the task failed before any user chat.
func (s *Server) resolveRetryPrompt(ctx context.Context, task loadedTask) (string, error) {
	var content sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT content FROM messages
		WHERE task_id = ? AND role = 'user' AND kind = 'text'
		ORDER BY created_at DESC LIMIT 1`, task.ID).Scan(&content)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if content.Valid {
		if s := strings.TrimSpace(content.String); s != "" {
			return s, nil
		}
	}
	if task.Description != "" {
		return task.Title + "\n\n" + task.Description, nil
	}
	return task.Title, nil
}

// handleCancelTask stops a task and parks it in `review` so the user
// can continue the conversation (e.g. ask the agent to redo the work)
// or click "Done!" to finalize. For running tasks we additionally tell
// the daemon to kill the claude subprocess; for review there's no live
// process so we just stamp the row. Either way the agent's slot is
// released and the dispatcher is notified so the next todo can run.
func (s *Server) handleCancelTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	task, ok, err := s.loadTask(r.Context(), u.ID, taskID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_task", "message": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task_not_found"})
		return
	}
	if !requireReviewer(w, task, u) {
		return
	}
	if task.Status != "running" && task.Status != "review" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not_cancellable", "message": task.Status})
		return
	}
	if task.Status == "running" && task.ChosenRuntimeID != "" {
		_ = s.hub.SendToRuntime(r.Context(), task.ChosenRuntimeID, protocol.TypeCancelTask, protocol.CancelTask{TaskID: taskID})
	}
	cancelNow := db.NowISO()
	_, _ = s.db.ExecContext(r.Context(), `
		UPDATE tasks SET status='review', conclusion='cancelled', finished_at=?, updated_at=?
		WHERE id=?`, cancelNow, cancelNow, taskID)
	s.hub.BroadcastTaskUpdate(u.ID, taskID)
	if task.AssignedAgentID != "" {
		s.dispatch.Notify(task.AssignedAgentID, u.ID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleArchiveTask moves a `done` task out of the main board: pulls
// the Claude session JSONL from the daemon (if applicable), caches it
// under <ArchiveDir>/<task_id>.jsonl, drops all message rows, and
// stamps `archived_at`. The frontend re-renders the report client-side
// via the vendored tracecc bundle, so after this call the daemon can
// go offline without breaking report access.
//
// Codex tasks have no session JSONL (no `--resume` upstream), so we
// archive them with a normalized messages snapshot instead — same
// artifact path, rendered client-side by renderMessagesReport.
//
// Daemon must be online for Claude tasks: 503 if not. Anything in
// running/review/todo is refused with 409 — the user has to land the
// task in done first (via /complete or /cancel).
func (s *Server) handleArchiveTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	if code, msg, status := s.archiveOneTask(r.Context(), u, taskID); code != "" {
		writeJSON(w, status, map[string]string{"error": code, "message": msg})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleArchiveTasksBatch archives many `done` tasks in one call. The
// request body is {"ids": [...]}. Each id runs the full single-task
// pipeline (archiveOneTask); per-task failures don't abort the batch —
// we collect them and report a summary. Always 200 unless the request
// itself is malformed, so the client can show "n archived, m skipped".
func (s *Server) handleArchiveTasksBatch(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": err.Error()})
		return
	}
	if len(body.IDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no_ids"})
		return
	}
	type result struct {
		ID    string `json:"id"`
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	results := make([]result, 0, len(body.IDs))
	archived := 0
	for _, id := range body.IDs {
		code, _, _ := s.archiveOneTask(r.Context(), u, id)
		if code == "" {
			archived++
			results = append(results, result{ID: id, OK: true})
		} else {
			results = append(results, result{ID: id, OK: false, Error: code})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"archived": archived,
		"failed":   len(body.IDs) - archived,
		"results":  results,
	})
}

// archiveOneTask runs the full archive pipeline for a single task:
// load → guard (done & not yet archived) → fetch the Claude session
// transcript → purge messages → stamp archived_at → tear down the
// workspace → broadcast. Returns ("", "", 0) on success; otherwise an
// error code, a human message, and the HTTP status the single-task
// handler should surface. Shared by the single and batch handlers.
func (s *Server) archiveOneTask(ctx context.Context, u *auth.User, taskID string) (code, message string, status int) {
	task, ok, err := s.loadTask(ctx, u.ID, taskID)
	if err != nil {
		return "load_task", err.Error(), http.StatusInternalServerError
	}
	if !ok {
		return "task_not_found", "task not found", http.StatusNotFound
	}
	if !canActOnTask(task, u) {
		return "forbidden", "only the reviewer can act on this task", http.StatusForbidden
	}
	if task.ArchivedAt != "" {
		return "already_archived", "task is already archived", http.StatusConflict
	}
	if task.Status != "done" {
		return "not_done", task.Status, http.StatusConflict
	}

	// Cache the rich session JSONL from the daemon (rendered client-side by
	// tracecc) before we purge messages below. The run's runtime must be
	// online → errors are fatal. A task with no session id (e.g. a run that
	// failed before claude reported one) just skips this.
	//
	// Codex tolerance: the daemon's session locator only searches
	// ~/.claude/projects, so a codex thread id always reports session_not_found.
	// For a non-claude agent we log and archive without a cached transcript
	// rather than hard-failing forever. Claude behaviour is unchanged: the
	// missing-agent / NULL-agent case is treated as claude (stays strict).
	if task.SessionID != "" && task.ChosenRuntimeID != "" {
		if err := s.fetchAndCacheSessionJSONL(ctx, task); err != nil {
			if isSessionNotFound(err) && s.taskAgentHarness(ctx, task) != protocol.HarnessClaude {
				slog.Info("archive: skipping session transcript for non-claude task",
					"task", taskID, "session_id", task.SessionID, "err", err)
			} else {
				return classifyArchiveError(err)
			}
		}
	}

	// Fallback artifact: when no rich session transcript was cached above
	// (codex threads have no ~/.claude session file; a claude run may have
	// died before reporting a session id), snapshot the message rows as
	// normalized JSONL so the archived task still has a viewable report.
	// This runs before the purge below — it's the last copy of the thread.
	if !s.archiveJSONLExists(taskID) {
		if err := s.cacheMessagesReport(ctx, taskID); err != nil {
			return "cache_messages", err.Error(), http.StatusInternalServerError
		}
	}

	// Drop messages + stamp archived_at. We do this without a
	// transaction: messages cascade is independent of the stamp, and
	// SQLite ordering preserves the invariant "if archived_at is set,
	// the messages purge happened (or is in progress)". A crash
	// between the two leaves orphan messages — they're harmless and
	// the next archive attempt is rejected by the already_archived
	// guard.
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM messages WHERE task_id = ?`, taskID); err != nil {
		return "purge_messages", err.Error(), http.StatusInternalServerError
	}
	archiveNow := db.NowISO()
	if _, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET archived_at = ?,
		                  updated_at  = ?
		 WHERE id = ?`, archiveNow, archiveNow, taskID); err != nil {
		return "mark_archived", err.Error(), http.StatusInternalServerError
	}
	// Tear down the per-task workspace on the daemon — rm -rf the folder
	// + unmirror plugin bindings. Best-effort: archive succeeds even if
	// the daemon is offline; PruneOrphans on daemon restart catches any
	// stragglers, and the rm -rf is harmless to retry.
	s.dispatchTaskWorkspaceCleanup(ctx, u.ID, task)
	s.hub.BroadcastTaskUpdate(u.ID, taskID)
	return "", "", 0
}

// dispatchTaskWorkspaceCleanup tells the daemon to uninstall the task
// workspace's project-scope plugins and rm -rf its directory. Called from
// archive/delete. Errors are logged but not returned: workspace teardown is
// best-effort (the DB authority has already moved on).
func (s *Server) dispatchTaskWorkspaceCleanup(ctx context.Context, userID string, task loadedTask) {
	if task.AssignedAgentID == "" || task.ChosenRuntimeID == "" {
		return // task never dispatched, no workspace to clean
	}
	// The daemon derives the workspace path from the task id; we pass the
	// persisted path too as a hint for older daemons. Send to the runtime the
	// task actually ran on.
	_ = s.hub.SendToRuntime(ctx, task.ChosenRuntimeID,
		protocol.TypeCleanupTaskWorkspace,
		protocol.CleanupTaskWorkspace{
			TaskID:            task.ID,
			TaskWorkspacePath: task.WorkspacePath,
		})
}

// fetchAndCacheSessionJSONL pulls the Claude session transcript via
// the daemon and writes it atomically to <ArchiveDir>/<task_id>.jsonl.
// Returns a sentinel error wrapping the underlying cause so the
// handler can pick an HTTP status — see classifyArchiveError.
func (s *Server) fetchAndCacheSessionJSONL(ctx context.Context, task loadedTask) error {
	var resp protocol.RespReadSessionJSONL
	err := s.hub.RPCWithTimeout(ctx, task.ChosenRuntimeID, protocol.TypeReqReadSessionJSONL,
		protocol.ReqReadSessionJSONL{SessionID: task.SessionID, WorkingDir: task.WorkspacePath},
		&resp, 30*time.Second)
	if err != nil {
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	if s.cfg.ArchiveDir == "" {
		return errors.New("archive_dir_not_configured")
	}
	path := s.archiveJSONLPath(task.ID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, resp.Content, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// cacheMessagesReport snapshots a task's message rows to
// <ArchiveDir>/<task_id>.jsonl as normalized message JSONL — one
// {role, kind, name, content, meta, created_at} object per line, the format
// renderMessagesReport renders client-side. This is the archive artifact for
// tasks with no rich session transcript (codex threads, claude runs that died
// before reporting a session id). No ArchiveDir or zero messages is a no-op:
// the task archives without a report, same as before this fallback existed.
func (s *Server) cacheMessagesReport(ctx context.Context, taskID string) error {
	if s.cfg.ArchiveDir == "" {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT role, kind, name, content, meta, created_at
		FROM messages WHERE task_id = ? ORDER BY created_at`, taskID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	var buf bytes.Buffer
	n := 0
	for rows.Next() {
		var (
			role, createdAt           string
			kind, name, content, meta sql.NullString
		)
		if err := rows.Scan(&role, &kind, &name, &content, &meta, &createdAt); err != nil {
			return err
		}
		line := map[string]any{"role": role, "created_at": createdAt}
		if kind.String != "" {
			line["kind"] = kind.String
		}
		if name.String != "" {
			line["name"] = name.String
		}
		if content.String != "" {
			line["content"] = content.String
		}
		// meta is stored as a JSON string; embed it as an object so the
		// renderer can read meta.command/query/input. Unparseable meta is
		// dropped rather than failing the archive.
		if meta.String != "" && json.Valid([]byte(meta.String)) {
			line["meta"] = json.RawMessage(meta.String)
		}
		b, err := json.Marshal(line)
		if err != nil {
			return err
		}
		buf.Write(b)
		buf.WriteByte('\n')
		n++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	path := s.archiveJSONLPath(taskID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func classifyArchiveError(err error) (code, message string, status int) {
	switch {
	case errors.Is(err, daemonws.ErrRuntimeOffline):
		return "daemon_offline", "daemon is offline; archive requires the daemon online to fetch the session transcript", http.StatusServiceUnavailable
	case errors.Is(err, daemonws.ErrRPCTimeout):
		return "daemon_timeout", "daemon did not respond in time", http.StatusGatewayTimeout
	}
	// Pass through daemon-side error codes ("session_not_found",
	// "file_too_large", "read_failed", "archive_dir_not_configured")
	// as the response code.
	return err.Error(), err.Error(), http.StatusBadGateway
}

// isSessionNotFound reports whether err is the daemon's "session not found"
// outcome specifically. fetchAndCacheSessionJSONL surfaces the daemon's
// {OK:false, Error:"session_not_found"} code as a plain errors.New, so this
// gates on that exact string. Transport failures (offline/timeout) are wrapped
// sentinels that carry richer text, so they never match here and stay fatal for
// every harness — only a genuine locate-miss is tolerated below.
func isSessionNotFound(err error) bool {
	if err == nil ||
		errors.Is(err, daemonws.ErrRuntimeOffline) ||
		errors.Is(err, daemonws.ErrRPCTimeout) {
		return false
	}
	return err.Error() == "session_not_found"
}

// taskAgentHarness returns the normalised harness of the task's assigned agent.
// A missing agent id, a deleted agent, or a NULL/blank stored harness all
// normalise to claude, so archive tolerance stays strict (claude behaviour)
// unless the agent is explicitly a non-claude harness.
func (s *Server) taskAgentHarness(ctx context.Context, task loadedTask) string {
	if task.AssignedAgentID == "" {
		return protocol.HarnessClaude
	}
	var harness sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT harness FROM agents WHERE id = ?`, task.AssignedAgentID).Scan(&harness)
	if err != nil || !harness.Valid {
		return protocol.HarnessClaude
	}
	return protocol.NormalizeHarness(harness.String)
}

// handleViewReportJSONL serves the cached report artifact so the frontend
// can render it client-side: Claude tasks cache a session transcript
// (rendered by tracecc), Codex/other tasks cache a normalized message
// snapshot (rendered by renderMessagesReport). 404s when no artifact was
// cached (e.g. a task with no messages) or the archive file was pruned.
func (s *Server) handleViewReportJSONL(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	task, ok, err := s.loadTask(r.Context(), u.ID, taskID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_task", "message": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task_not_found"})
		return
	}
	if task.ArchivedAt == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_archived"})
		return
	}
	path := s.archiveJSONLPath(taskID)
	if _, err := os.Stat(path); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no_report"})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, path)
}

// handleDeleteTask removes a task and its messages. Running tasks are
// refused with 409 — the caller must cancel first so the daemon-side
// claude subprocess is torn down cleanly before the row goes away.
// `messages` is wired with ON DELETE CASCADE so we don't have to delete
// it explicitly.
func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	if code, msg, status := s.deleteOneTask(r.Context(), u, taskID); code != "" {
		writeJSON(w, status, map[string]string{"error": code, "message": msg})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDeleteTasksBatch deletes many tasks in one call regardless of
// status (delete is the one action every state allows). Body is
// {"ids": [...]}. Mirrors the archive/complete batch handlers: each id
// runs deleteOneTask, per-task failures (e.g. a `running` task that must
// be cancelled first) don't abort the batch, and the response summarizes
// {deleted, failed, results}.
func (s *Server) handleDeleteTasksBatch(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": err.Error()})
		return
	}
	if len(body.IDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no_ids"})
		return
	}
	type result struct {
		ID    string `json:"id"`
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	results := make([]result, 0, len(body.IDs))
	deleted := 0
	for _, id := range body.IDs {
		code, _, _ := s.deleteOneTask(r.Context(), u, id)
		if code == "" {
			deleted++
			results = append(results, result{ID: id, OK: true})
		} else {
			results = append(results, result{ID: id, OK: false, Error: code})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": deleted,
		"failed":  len(body.IDs) - deleted,
		"results": results,
	})
}

// deleteOneTask removes a single task and its side artifacts (cached
// transcript, workspace, plugin mirrors). Refuses `running` tasks — they
// must be cancelled first. Returns ("", "", 0) on success; otherwise an
// error code, a message, and the HTTP status the single-task handler
// should surface. Shared by the single and batch delete handlers.
func (s *Server) deleteOneTask(ctx context.Context, u *auth.User, taskID string) (code, message string, status int) {
	task, ok, err := s.loadTask(ctx, u.ID, taskID)
	if err != nil {
		return "load_task", err.Error(), http.StatusInternalServerError
	}
	if !ok {
		return "task_not_found", "task not found", http.StatusNotFound
	}
	if !canActOnTask(task, u) {
		return "forbidden", "only the reviewer can act on this task", http.StatusForbidden
	}
	if task.Status == "running" {
		return "task_running", "cancel the task before deleting", http.StatusConflict
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, taskID)
	if err != nil {
		return "delete_task", err.Error(), http.StatusInternalServerError
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "task_not_found", "task not found", http.StatusNotFound
	}
	// Clean up any cached archive artifact. The file may or may not
	// exist (depends on whether the task was archived first); ENOENT
	// is fine.
	if s.cfg.ArchiveDir != "" {
		_ = os.Remove(s.archiveJSONLPath(taskID))
	}
	// rm -rf the per-task workspace + drop plugin mirrors.
	s.dispatchTaskWorkspaceCleanup(ctx, u.ID, task)
	s.hub.BroadcastTaskDelete(u.ID, taskID)
	if task.AssignedAgentID != "" {
		s.dispatch.Notify(task.AssignedAgentID, u.ID)
	}
	return "", "", 0
}

// handleCompleteTask moves a `review` task to `done` with
// conclusion='completed'. This is how a user signals "I'm satisfied,
// release the agent" so the per-agent dispatcher can pick up the next
// todo. Calling on a task that isn't in review is a 409 — `running`
// tasks go through /cancel, `done` is already terminal.
func (s *Server) handleCompleteTask(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	if code, msg, status := s.completeOneTask(r.Context(), u, taskID); code != "" {
		writeJSON(w, status, map[string]string{"error": code, "message": msg})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleCompleteTasksBatch moves many `review` tasks to `done` in one
// call. Body is {"ids": [...]}. Mirrors handleArchiveTasksBatch: each id
// runs completeOneTask, per-task failures don't abort the batch, and the
// response summarizes {completed, failed, results}.
func (s *Server) handleCompleteTasksBatch(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": err.Error()})
		return
	}
	if len(body.IDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no_ids"})
		return
	}
	type result struct {
		ID    string `json:"id"`
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	results := make([]result, 0, len(body.IDs))
	completed := 0
	for _, id := range body.IDs {
		code, _, _ := s.completeOneTask(r.Context(), u, id)
		if code == "" {
			completed++
			results = append(results, result{ID: id, OK: true})
		} else {
			results = append(results, result{ID: id, OK: false, Error: code})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"completed": completed,
		"failed":    len(body.IDs) - completed,
		"results":   results,
	})
}

// completeOneTask moves a single `review` task to `done`. Returns
// ("", "", 0) on success; otherwise an error code, a message, and the
// HTTP status the single-task handler should surface. Shared by the
// single and batch complete handlers.
func (s *Server) completeOneTask(ctx context.Context, u *auth.User, taskID string) (code, message string, status int) {
	task, ok, err := s.loadTask(ctx, u.ID, taskID)
	if err != nil {
		return "load_task", err.Error(), http.StatusInternalServerError
	}
	if !ok {
		return "task_not_found", "task not found", http.StatusNotFound
	}
	if !canActOnTask(task, u) {
		return "forbidden", "only the reviewer can act on this task", http.StatusForbidden
	}
	if task.Status != "review" {
		return "not_in_review", task.Status, http.StatusConflict
	}
	completeNow := db.NowISO()
	if _, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status='done', conclusion='completed', finished_at=?, updated_at=?
		WHERE id=? AND status='review'`, completeNow, completeNow, taskID); err != nil {
		return "complete_failed", err.Error(), http.StatusInternalServerError
	}
	s.hub.BroadcastTaskUpdate(u.ID, taskID)
	if task.AssignedAgentID != "" {
		s.dispatch.Notify(task.AssignedAgentID, u.ID)
	}
	return "", "", 0
}

// --- helpers ------------------------------------------------------------

type loadedTask struct {
	ID              string
	Title           string
	Description     string
	Status          string
	AssignedAgentID string
	SessionID       string
	ArchivedAt      string
	WorkspacePath   string
	ChosenRuntimeID string
	OwnerID         string // user_id — the creator
	ReviewerID      string // reviewer_id — may be empty if the reviewer was deleted
}

// Reviewer is the member who runs + acts on the task: the explicit reviewer, or
// the creator when none is set. This is the dispatch dimension and the only
// account allowed to mutate the task.
func (t loadedTask) Reviewer() string {
	if t.ReviewerID != "" {
		return t.ReviewerID
	}
	return t.OwnerID
}

// loadTask fetches a task by id. Reads are org-wide by design (internal team
// tool), so this is not user-scoped; callers that MUTATE must check
// task.Reviewer() == userID (see requireReviewer). The userID arg is kept for
// call-site symmetry but does not scope the lookup.
func (s *Server) loadTask(ctx context.Context, _ /* userID */, taskID string) (loadedTask, bool, error) {
	var (
		t             loadedTask
		desc          sql.NullString
		agentID       sql.NullString
		sessionID     sql.NullString
		archivedAt    sql.NullString
		workspacePath sql.NullString
		chosenRuntime sql.NullString
		reviewerID    sql.NullString
	)
	err := s.db.QueryRowContext(
		ctx, `
		SELECT id, title, description, status, assigned_agent_id, agent_session_id, archived_at, workspace_path, chosen_runtime_id, user_id, reviewer_id
		FROM tasks WHERE id = ?`, taskID,
	).Scan(&t.ID, &t.Title, &desc, &t.Status, &agentID, &sessionID, &archivedAt, &workspacePath, &chosenRuntime, &t.OwnerID, &reviewerID)
	if errors.Is(err, sql.ErrNoRows) {
		return t, false, nil
	}
	if err != nil {
		return t, false, err
	}
	t.Description = desc.String
	t.AssignedAgentID = agentID.String
	t.SessionID = sessionID.String
	t.ArchivedAt = archivedAt.String
	t.WorkspacePath = workspacePath.String
	t.ChosenRuntimeID = chosenRuntime.String
	t.ReviewerID = reviewerID.String
	return t, true, nil
}

// canActOnTask reports whether u may mutate the task. The reviewer always can;
// the admin can act on any task (delete/move/etc.) as a team-wide override.
func canActOnTask(t loadedTask, u *auth.User) bool {
	return u.IsAdmin || t.Reviewer() == u.ID
}

// requireReviewer writes a 403 and returns false when the user may not act on
// the task. Mutations (chat/complete/cancel/start/retry/delete/archive) are
// reviewer-only — except the admin, who may act on any task. The creator gets
// view access via loadTask but cannot act.
func requireReviewer(w http.ResponseWriter, t loadedTask, u *auth.User) bool {
	if !canActOnTask(t, u) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "message": "only the reviewer can act on this task"})
		return false
	}
	return true
}

// sendChatTurn dispatches a chat/retry turn for an in-progress task. It picks
// the runtime (preferring the task's chosen_runtime_id, then the agent's
// preferred runtime, then any online one), persists that choice, and sends a
// ChatMessage carrying the agent's manifest so the daemon (re-)materializes
// the same per-task workspace. Returns daemonws.ErrRuntimeOffline when the
// user has no online runtime.
func (s *Server) sendChatTurn(ctx context.Context, userID string, task *loadedTask, agent agentResolved, content string) error {
	runtimeID := pickOnlineRuntime(ctx, s.db, userID, agent.PreferredRuntimeID, task.ChosenRuntimeID, agent.Harness, s.runtimeHasHarness(agent.Harness))
	if runtimeID == "" {
		return daemonws.ErrRuntimeOffline
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE tasks SET chosen_runtime_id=? WHERE id=?`, runtimeID, task.ID)
	task.ChosenRuntimeID = runtimeID
	sandbox := agent.Sandbox
	// Drain the task's pending attachment queue into this dispatch; the daemon
	// writes the files into the workspace before the CLI starts.
	atts, attIDs, aErr := pendingAttachments(ctx, s.db, taskAttachmentQueue, task.ID)
	if aErr != nil {
		slog.Warn("load pending attachments", "task", task.ID, "err", aErr)
		atts, attIDs = nil, nil
	}
	err := s.hub.SendToRuntime(ctx, runtimeID, protocol.TypeChatMessage, protocol.ChatMessage{
		TaskID:                    task.ID,
		AgentID:                   agent.ID,
		Capabilities:              agent.Capabilities,
		CapabilityMarketplaceURLs: marketplaceURLsForCapabilities(ctx, s.db, agent.OwnerUserID, agent.Capabilities),
		AgentDescription:          agent.Description,
		Content:                   content,
		ResumeSessionID:           task.SessionID,
		Sandbox:                   &sandbox,
		Model:                     agent.Model,
		Harness:                   agent.Harness,
		Attachments:               atts,
	})
	if err == nil {
		markAttachmentsDelivered(ctx, s.db, taskAttachmentQueue, attIDs)
	}
	return err
}

// handleResolveTaskFile resolves a path reference (as it appeared in the
// transcript) to a real file under the task's workspace, by asking the daemon
// to try the literal path then walk the workspace tree. Powers the SPA's
// "open in VS Code" deep-link so links work even when the printed path doesn't
// sit exactly where the text said. Returns {found:false} (not an error) when
// the runtime is offline or nothing matches, so the client can fall back.
func (s *Server) handleResolveTaskFile(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	taskID := chi.URLParam(r, "id")
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	task, ok, err := s.loadTask(r.Context(), u.ID, taskID)
	if err != nil || !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task_not_found"})
		return
	}
	if ref == "" || task.WorkspacePath == "" || task.ChosenRuntimeID == "" {
		writeJSON(w, http.StatusOK, protocol.RespResolveWorkspaceFile{Found: false})
		return
	}
	var resp protocol.RespResolveWorkspaceFile
	if err := s.hub.RPCWithTimeout(
		r.Context(), task.ChosenRuntimeID,
		protocol.TypeReqResolveWorkspaceFile,
		protocol.ReqResolveWorkspaceFile{Workspace: task.WorkspacePath, Ref: ref},
		&resp, 15*time.Second,
	); err != nil {
		// Offline / timeout / RPC error → not resolvable; let the client fall
		// back to its naive path. Not a hard failure.
		writeJSON(w, http.StatusOK, protocol.RespResolveWorkspaceFile{Found: false})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) loadAgentForUser(ctx context.Context, userID, agentID string) (agentResolved, bool, error) {
	var a agentResolved
	var sandboxInt int
	var prefRT, desc sql.NullString
	var capsJSON string
	// Public agents are usable by anyone, so accept an agent the caller owns
	// OR any public agent. The task itself still belongs to the caller.
	var modelNull sql.NullString
	var harnessStr string
	err := s.db.QueryRowContext(
		ctx, `
		SELECT id, name, user_id, preferred_runtime_id, capabilities, description, sandbox, model, harness
		FROM agents WHERE id = ? AND (user_id = ? OR visibility = 'public')`, agentID, userID,
	).Scan(&a.ID, &a.Name, &a.OwnerUserID, &prefRT, &capsJSON, &desc, &sandboxInt, &modelNull, &harnessStr)
	if errors.Is(err, sql.ErrNoRows) {
		return a, false, nil
	}
	if err != nil {
		return a, false, err
	}
	a.PreferredRuntimeID = prefRT.String
	a.Capabilities = parseCapabilities(capsJSON)
	a.Description = desc.String
	a.Sandbox = sandboxInt == 1
	a.Model = modelNull.String
	a.Harness = protocol.NormalizeHarness(harnessStr)
	return a, true, nil
}

// userCanUseAgent reports whether the user may assign tasks to the agent: it's
// theirs, or it's public. Tasks on a public agent still belong to the caller
// and run on the caller's runtime (the dispatcher claims per task owner).
func (s *Server) userCanUseAgent(ctx context.Context, userID, agentID string) bool {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM agents WHERE id = ? AND (user_id = ? OR visibility = 'public')`,
		agentID, userID).Scan(&n)
	return err == nil
}
