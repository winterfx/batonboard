package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/daemonws"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

type agentDTO struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Description        string   `json:"description,omitempty"`
	Capabilities       []string `json:"capabilities"`
	PreferredRuntimeID string   `json:"preferred_runtime_id,omitempty"`
	Visibility         string   `json:"visibility"`
	// Owned is true when the caller owns this agent. Public agents from other
	// users appear in the list with owned=false (read-only to the caller).
	Owned         bool   `json:"owned"`
	IsDefault     bool   `json:"is_default"`
	MaxConcurrent int    `json:"max_concurrent"`
	Status        string `json:"status"`
	Sandbox       bool   `json:"sandbox"`
	Model         string `json:"model,omitempty"`
	Harness       string `json:"harness"`
	CreatedAt     string `json:"created_at"`
}

// handleListAgents returns the current user's agents. Agents are portable
// capability manifests now — not bound to any runtime — so there's no
// per-runtime filtering. Seeds the default agent templates on first touch.
func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	// The caller's own agents, plus any public agent from anyone else.
	rows, err := s.db.QueryContext(
		r.Context(), `
		SELECT id, user_id, name, description, capabilities,
		       preferred_runtime_id, visibility, is_default, max_concurrent, status, sandbox, model, harness, created_at
		FROM agents WHERE user_id = ? OR visibility = 'public' ORDER BY created_at`, u.ID,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_agents", "message": err.Error()})
		return
	}
	defer func() { _ = rows.Close() }()
	out := []agentDTO{}
	for rows.Next() {
		var (
			a          agentDTO
			ownerID    string
			descNull   sql.NullString
			capsJSON   string
			prefRTNull sql.NullString
			defaultInt int
			sandboxInt int
			modelNull  sql.NullString
			harnessStr string
		)
		if err := rows.Scan(&a.ID, &ownerID, &a.Name, &descNull, &capsJSON,
			&prefRTNull, &a.Visibility, &defaultInt, &a.MaxConcurrent, &a.Status, &sandboxInt, &modelNull, &harnessStr, &a.CreatedAt); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan_agent", "message": err.Error()})
			return
		}
		a.Owned = ownerID == u.ID
		a.Description = descNull.String
		a.Capabilities = parseCapabilities(capsJSON)
		a.PreferredRuntimeID = prefRTNull.String
		a.IsDefault = defaultInt == 1
		a.Sandbox = sandboxInt == 1
		a.Model = modelNull.String
		a.Harness = protocol.NormalizeHarness(harnessStr)
		if a.MaxConcurrent == 0 {
			a.MaxConcurrent = 1
		}
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, out)
}

// parseCapabilities decodes the agents.capabilities JSON column into a
// string slice, tolerating null/garbage by returning an empty slice.
func parseCapabilities(raw string) []string {
	out := []string{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		out = []string{}
	}
	return out
}

type createAgentReq struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Capabilities is a list of marketplace plugin IDs the agent declares.
	// They're installed project-scope into the task workspace at dispatch.
	Capabilities []string `json:"capabilities"`
	// PreferredRuntimeID is an optional dispatch hint; when set and online the
	// dispatcher prefers it, otherwise it picks any online runtime.
	PreferredRuntimeID string `json:"preferred_runtime_id"`
	// Visibility is "private" (default) or "public". Public agents show up in
	// every user's agent list.
	Visibility    string `json:"visibility"`
	IsDefault     bool   `json:"is_default"`
	MaxConcurrent int    `json:"max_concurrent"`
	// Sandbox is the per-agent filesystem-sandbox toggle. A nil pointer (field
	// omitted) defaults to true — sandboxed, the secure default.
	Sandbox *bool `json:"sandbox"`
	// Model, when non-empty, is passed as --model to the claude CLI so the
	// cc-switch proxy can route this agent to a specific provider.
	Model string `json:"model,omitempty"`
	// Harness identifies which CLI drives this agent ("claude" or "codex").
	// An empty value normalises to "claude" for wire compatibility.
	Harness string `json:"harness,omitempty"`
}

// handleCreateAgent creates an agent. This is a pure DB insert — no daemon
// RPC — so agents can be created with no runtime online (and seeded as
// templates). The workspace is built from this manifest at task dispatch.
func (s *Server) handleCreateAgent(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	var req createAgentReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_fields", "message": "name is required"})
		return
	}
	// Validate and normalise harness.
	if !protocol.ValidHarness(req.Harness) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid harness", "message": "harness must be 'claude' or 'codex'"})
		return
	}
	harness := protocol.NormalizeHarness(req.Harness)
	// Sandbox is claude-only.
	if harness != protocol.HarnessClaude {
		if req.Sandbox != nil && *req.Sandbox {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "sandbox is claude-only"})
			return
		}
	}
	// Visibility defaults to private; only 'public' widens it.
	visibility := "private"
	if req.Visibility == "public" {
		visibility = "public"
	}
	// Optional preferred runtime must belong to the user when provided.
	if req.PreferredRuntimeID != "" && !s.userOwnsRuntime(r.Context(), u.ID, req.PreferredRuntimeID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "runtime_not_found"})
		return
	}

	id := uuid.NewString()
	defaultInt := 0
	if req.IsDefault {
		defaultInt = 1
	}
	// Default to 3 when the client omits the field. Per-task workspace
	// isolates concurrent runs, so the cap is a machine-resource throttle
	// (CPU/RAM/API rate) rather than a collision-avoidance knob.
	maxConc := req.MaxConcurrent
	if maxConc < 1 {
		maxConc = 3
	}
	if maxConc > 5 {
		maxConc = 5
	}
	capsJSON, _ := json.Marshal(normalizeStrings(req.Capabilities))
	// Sandbox defaults to on when the client omits it.
	sandboxInt := 1
	if req.Sandbox != nil && !*req.Sandbox {
		sandboxInt = 0
	}
	// Sandbox is claude-only; a non-claude agent always stores 0 regardless of
	// what the caller sent (an omitted flag defaults to 1, which would otherwise
	// contradict the claude-only validation above).
	if harness != protocol.HarnessClaude {
		sandboxInt = 0
	}
	_, err := s.db.ExecContext(
		r.Context(), `
		INSERT INTO agents (id, user_id, name, description, capabilities, preferred_runtime_id, visibility, is_default, max_concurrent, sandbox, model, harness)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, u.ID, req.Name, nullIfEmpty(strings.TrimSpace(req.Description)),
		string(capsJSON),
		nullIfEmpty(req.PreferredRuntimeID), visibility, defaultInt, maxConc, sandboxInt,
		nullIfEmpty(strings.TrimSpace(req.Model)),
		harness,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "insert_agent", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id})
}

// handleUpdateAgent edits an existing agent's manifest in place. Like create,
// it's a pure DB write — no daemon RPC — since the workspace is rebuilt from
// the manifest at the next task dispatch; in-flight tasks keep the manifest
// they were dispatched with. Owner-only: the UPDATE is scoped to the caller's
// user_id, so a public agent shared from another user is read-only here.
//
// The payload is the same shape as create: every editable field is replaced,
// so the client sends the full form back. Validation mirrors handleCreateAgent.
func (s *Server) handleUpdateAgent(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	id := chi.URLParam(r, "id")
	var req createAgentReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_fields", "message": "name is required"})
		return
	}
	// Validate and normalise harness.
	if !protocol.ValidHarness(req.Harness) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid harness", "message": "harness must be 'claude' or 'codex'"})
		return
	}
	harness := protocol.NormalizeHarness(req.Harness)
	// Sandbox is claude-only.
	if harness != protocol.HarnessClaude {
		if req.Sandbox != nil && *req.Sandbox {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "sandbox is claude-only"})
			return
		}
	}
	visibility := "private"
	if req.Visibility == "public" {
		visibility = "public"
	}
	if req.PreferredRuntimeID != "" && !s.userOwnsRuntime(r.Context(), u.ID, req.PreferredRuntimeID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "runtime_not_found"})
		return
	}
	defaultInt := 0
	if req.IsDefault {
		defaultInt = 1
	}
	maxConc := req.MaxConcurrent
	if maxConc < 1 {
		maxConc = 3
	}
	if maxConc > 5 {
		maxConc = 5
	}
	capsJSON, _ := json.Marshal(normalizeStrings(req.Capabilities))
	// Sandbox defaults to on when the client omits it, matching create.
	sandboxInt := 1
	if req.Sandbox != nil && !*req.Sandbox {
		sandboxInt = 0
	}
	// Sandbox is claude-only; force 0 for a non-claude agent so an omitted flag
	// can't persist sandbox=1 in contradiction of the validation above.
	if harness != protocol.HarnessClaude {
		sandboxInt = 0
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "begin_tx", "message": err.Error()})
		return
	}
	defer func() { _ = tx.Rollback() }()

	// Read the stored harness and capabilities inside the transaction: harness
	// changes trigger session invalidation; capabilities changes trigger plugin GC.
	var storedHarness, storedCapsJSON string
	err = tx.QueryRowContext(
		r.Context(),
		`SELECT harness, capabilities FROM agents WHERE id = ? AND user_id = ?`, id, u.ID,
	).Scan(&storedHarness, &storedCapsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent_not_found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_agent", "message": err.Error()})
		return
	}
	storedHarness = protocol.NormalizeHarness(storedHarness)

	res, err := tx.ExecContext(
		r.Context(), `
		UPDATE agents
		SET name = ?, description = ?, capabilities = ?, preferred_runtime_id = ?,
		    visibility = ?, is_default = ?, max_concurrent = ?, sandbox = ?, model = ?, harness = ?
		WHERE id = ? AND user_id = ?`,
		req.Name, nullIfEmpty(strings.TrimSpace(req.Description)), string(capsJSON),
		nullIfEmpty(req.PreferredRuntimeID), visibility, defaultInt, maxConc, sandboxInt,
		nullIfEmpty(strings.TrimSpace(req.Model)),
		harness,
		id, u.ID,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update_agent", "message": err.Error()})
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent_not_found"})
		return
	}

	// When the harness changes, invalidate cached sessions so the next run
	// uses the new CLI from a clean state.
	if storedHarness != harness {
		if _, err := tx.ExecContext(
			r.Context(),
			`DELETE FROM conversation_agent_sessions WHERE agent_id = ?`, id,
		); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "invalidate_sessions", "message": err.Error()})
			return
		}
		if _, err := tx.ExecContext(
			r.Context(),
			`UPDATE tasks SET agent_session_id = NULL WHERE assigned_agent_id = ?`, id,
		); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "invalidate_task_sessions", "message": err.Error()})
			return
		}
	}

	if err := tx.Commit(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "commit_tx", "message": err.Error()})
		return
	}

	// Wake the per-agent dispatcher so it re-reads the manifest — e.g. a
	// changed max_concurrent takes effect without waiting for an unrelated
	// Notify.
	s.dispatch.Notify(id, u.ID)

	// When the capabilities set actually changed, GC pocket-installed plugins
	// across all runtimes so removed plugins don't accumulate. Fire-and-forget:
	// the HTTP response must not wait on daemon shells.
	if string(capsJSON) != storedCapsJSON {
		go s.gcPluginsAllRuntimes(context.Background())
	}

	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

func nullIfEmpty(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

// normalizeStrings trims, drops empties, and de-dups while preserving order.
func normalizeStrings(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// handleSetAgentVisibility flips an agent between 'private' (owner-only) and
// 'public' (listed for every user). Owner-only: the UPDATE is scoped to the
// caller's user_id, so a public agent shared from another user can't be
// retoggled by a non-owner. Pure DB write — no daemon RPC.
func (s *Server) handleSetAgentVisibility(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	id := chi.URLParam(r, "id")
	var req struct {
		Visibility string `json:"visibility"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	req.Visibility = strings.TrimSpace(req.Visibility)
	if req.Visibility != "public" && req.Visibility != "private" {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "invalid_visibility",
			"message": "visibility must be 'public' or 'private'",
		})
		return
	}
	res, err := s.db.ExecContext(
		r.Context(),
		`UPDATE agents SET visibility = ? WHERE id = ? AND user_id = ?`,
		req.Visibility, id, u.ID,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update_agent", "message": err.Error()})
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent_not_found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": id, "visibility": req.Visibility})
}

// handleDeleteAgent removes the agent row. An agent no longer owns a
// machine-local working directory, so there's nothing to rm -rf on a runtime
// — deletion is a pure DB delete. Per-task workspaces are cleaned via the
// task archive/delete path independently. Refuses while the agent still owns
// un-archived tasks.
func (s *Server) handleDeleteAgent(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	id := chi.URLParam(r, "id")

	var pending int
	_ = s.db.QueryRowContext(
		r.Context(),
		`SELECT COUNT(*) FROM tasks WHERE assigned_agent_id = ? AND archived_at IS NULL`,
		id,
	).Scan(&pending)
	if pending > 0 {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error":   "agent_has_unarchived_tasks",
			"message": fmt.Sprintf("This agent still has %d task(s) that aren't archived. Archive or delete them before deleting the agent.", pending),
		})
		return
	}

	res, err := s.db.ExecContext(r.Context(), `DELETE FROM agents WHERE id = ? AND user_id = ?`, id, u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete_agent", "message": err.Error()})
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "agent_not_found"})
		return
	}
	// Wake the per-agent consumer so it discovers the agent is gone and
	// tears itself down. Without this the goroutine would sit idle until
	// some unrelated Notify happened to mention this agentID.
	s.dispatch.NotifyAgentGone(id)

	// GC pocket-installed plugins on all runtimes now that this agent's
	// capabilities are no longer referenced. Fire-and-forget.
	go s.gcPluginsAllRuntimes(context.Background())

	w.WriteHeader(http.StatusNoContent)
}

// handleRuntimeMkdir proxies a validate_dir RPC with Create=true to the
// runtime's daemon — it both creates and validates the path. Used by the
// dir-browser's "+ New folder" affordance so the user can spin up a
// throwaway workspace under /tmp/agents/ (or any other browse_root)
// without dropping to a shell.
func (s *Server) handleRuntimeMkdir(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	runtimeID := chi.URLParam(r, "id")
	if !s.userOwnsRuntime(r.Context(), u.ID, runtimeID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "runtime_not_found"})
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	req.Path = strings.TrimSpace(req.Path)
	if req.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_path"})
		return
	}
	var vres protocol.RespValidateDir
	err := s.hub.RPC(r.Context(), runtimeID, protocol.TypeReqValidateDir,
		protocol.ReqValidateDir{Path: req.Path, Create: true}, &vres)
	switch {
	case errors.Is(err, daemonws.ErrRuntimeOffline):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "runtime_offline"})
		return
	case errors.Is(err, daemonws.ErrRPCTimeout):
		writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "runtime_timeout"})
		return
	case err != nil:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "rpc_failed", "message": err.Error()})
		return
	}
	if !vres.OK {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error":   "mkdir_rejected",
			"message": vres.Error,
		})
		return
	}
	writeJSON(w, http.StatusOK, vres)
}

// handleListRuntimeDir proxies a list_dir RPC to the runtime's daemon.
// Path is taken from the ?path= query param; empty means "list roots".
func (s *Server) handleListRuntimeDir(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	runtimeID := chi.URLParam(r, "id")
	if !s.userOwnsRuntime(r.Context(), u.ID, runtimeID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "runtime_not_found"})
		return
	}
	var out protocol.RespListDir
	err := s.hub.RPC(r.Context(), runtimeID, protocol.TypeReqListDir,
		protocol.ReqListDir{Path: r.URL.Query().Get("path")}, &out)
	switch {
	case errors.Is(err, daemonws.ErrRuntimeOffline):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "runtime_offline"})
		return
	case errors.Is(err, daemonws.ErrRPCTimeout):
		writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "runtime_timeout"})
		return
	case err != nil:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "rpc_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) userOwnsRuntime(ctx context.Context, userID, runtimeID string) bool {
	var owner string
	err := s.db.QueryRowContext(ctx, `SELECT user_id FROM runtimes WHERE id = ?`, runtimeID).Scan(&owner)
	return err == nil && owner == userID
}
