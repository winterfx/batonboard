package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/db"
)

// app_settings keys. These are team-wide (one service account, one
// notification channel) — there is no per-user settings any more.
const (
	appKeyTeamsWebhook = "teams_webhook_url"
	appKeyJiraEmail    = "jira_email"
	appKeyJiraTokenEnc = "jira_api_token_enc"
	appKeyGitHubEnc    = "github_token_enc"
	// Planner keys have no UI: the chat planner is an anonymous one-shot
	// routing call that borrows the @-mentioned agents' harness/model (see
	// conversation_orchestrate.go plannerTargets), so there is nothing for a
	// user to configure. The keys remain readable as a break-glass override
	// settable directly in the DB.
	appKeyPlannerHarness = "planner_harness"
	appKeyPlannerModel   = "planner_model"
)

// appSetting reads one global setting value, or "" when unset / on error.
func (s *Server) appSetting(ctx context.Context, key string) string {
	var v string
	_ = s.db.QueryRowContext(ctx,
		`SELECT setting_value FROM app_settings WHERE setting_key = ?`, key).Scan(&v)
	return v
}

// loadAppSettings reads the whole (tiny) global settings table into a map.
func (s *Server) loadAppSettings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT setting_key, setting_value FROM app_settings`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err == nil {
			out[k] = v
		}
	}
	return out, nil
}

// setAppSetting upserts one global setting.
func (s *Server) setAppSetting(ctx context.Context, key, value string) error {
	var stmt string
	if s.dialect == db.MySQL {
		stmt = `INSERT INTO app_settings (setting_key, setting_value, updated_at) VALUES (?, ?, ?)
			ON DUPLICATE KEY UPDATE setting_value = VALUES(setting_value), updated_at = VALUES(updated_at)`
	} else {
		stmt = `INSERT INTO app_settings (setting_key, setting_value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(setting_key) DO UPDATE SET setting_value = excluded.setting_value, updated_at = excluded.updated_at`
	}
	_, err := s.db.ExecContext(ctx, stmt, key, value, db.NowISO())
	return err
}

// settingsDTO is the wire shape for GET/PATCH /api/settings.
//
// These settings are global (team-wide): any authenticated member can read
// and edit them — consistent with this being an internal team tool where the
// member directory and task board are already org-wide.
//
// Secret discipline: plaintext tokens are NEVER returned by GET. Instead GET
// reports *_token_set (whether a token is stored) and *_global_available
// (whether the server has env-level fallback creds). On PATCH, an empty token
// field means "leave unchanged"; a non-empty one is encrypted and stored; the
// clear_* bools wipe a stored token.
type settingsDTO struct {
	TeamsWebhookURL string `json:"teams_webhook_url"`

	// Jira integration (non-secret, echoed back). The Jira site is fixed
	// server-side via env, so only the shared account email is editable here.
	JiraEmail string `json:"jira_email"`

	// Read-only status flags (GET only).
	JiraTokenSet          bool `json:"jira_token_set"`
	GitHubTokenSet        bool `json:"github_token_set"`
	JiraGlobalAvailable   bool `json:"jira_global_available"`
	GitHubGlobalAvailable bool `json:"github_global_available"`

	// Write-only secret inputs (PATCH only; never populated on GET).
	JiraAPIToken     string `json:"jira_api_token,omitempty"`
	GitHubToken      string `json:"github_token,omitempty"`
	ClearJiraToken   bool   `json:"clear_jira_token,omitempty"`
	ClearGitHubToken bool   `json:"clear_github_token,omitempty"`
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	m, err := s.loadAppSettings(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load_settings", "message": err.Error()})
		return
	}
	dto := settingsDTO{
		TeamsWebhookURL: m[appKeyTeamsWebhook],
		JiraEmail:       m[appKeyJiraEmail],
		JiraTokenSet:    m[appKeyJiraTokenEnc] != "",
		GitHubTokenSet:  m[appKeyGitHubEnc] != "",
	}
	// Global fallback availability mirrors what makeCredsLoader falls back to.
	dto.JiraGlobalAvailable = s.cfg.JiraBaseURL != "" && s.cfg.JiraEmail != "" && s.cfg.JiraAPIToken != ""
	dto.GitHubGlobalAvailable = os.Getenv("GITHUB_TOKEN") != ""
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	// Global settings are team-wide; only the admin may change them. Any
	// authenticated member can still read them via GET.
	if !u.IsAdmin {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "message": "admin only"})
		return
	}
	var req settingsDTO
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}

	// Non-secret fields: the request carries the full value, so write it as-is.
	for _, kv := range []struct{ key, val string }{
		{appKeyTeamsWebhook, strings.TrimSpace(req.TeamsWebhookURL)},
		{appKeyJiraEmail, strings.TrimSpace(req.JiraEmail)},
	} {
		if err := s.setAppSetting(r.Context(), kv.key, kv.val); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update_settings", "message": err.Error()})
			return
		}
	}

	// Secret keys: clear_* wins; otherwise a non-empty value is encrypted and
	// stored; empty + no clear = leave unchanged.
	if !s.applyTokenSetting(w, r, appKeyJiraTokenEnc, strings.TrimSpace(req.JiraAPIToken), req.ClearJiraToken) {
		return
	}
	if !s.applyTokenSetting(w, r, appKeyGitHubEnc, strings.TrimSpace(req.GitHubToken), req.ClearGitHubToken) {
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// applyTokenSetting writes one encrypted global secret. Returns false (after
// writing an error response) if the update was needed but failed. key is a
// trusted constant from the caller, never user input.
func (s *Server) applyTokenSetting(w http.ResponseWriter, r *http.Request, key, plaintext string, clear bool) bool {
	switch {
	case clear:
		if _, err := s.db.ExecContext(r.Context(),
			`DELETE FROM app_settings WHERE setting_key = ?`, key); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update_settings", "message": err.Error()})
			return false
		}
	case plaintext != "":
		if s.box == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "encryption_not_configured",
				"message": "set ENCRYPTION_KEY on the server to store integration tokens",
			})
			return false
		}
		enc, err := s.box.Encrypt(plaintext)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encrypt_token", "message": err.Error()})
			return false
		}
		if err := s.setAppSetting(r.Context(), key, enc); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "update_settings", "message": err.Error()})
			return false
		}
	}
	// empty + no clear → leave unchanged.
	return true
}
