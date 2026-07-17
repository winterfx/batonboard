package server

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/notify"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// teamMemberDTO is a directory row for the task board's member filter.
type teamMemberDTO struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

// handleListTeamMembers returns every registered user. Any authenticated
// user can read it — task visibility is org-wide by design (this is an
// internal team tool); mutations stay owner-scoped.
func (s *Server) handleListTeamMembers(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.QueryContext(
		r.Context(), `
		SELECT id, email, name FROM users ORDER BY COALESCE(name, email)`,
	)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_members"})
		return
	}
	defer func() { _ = rows.Close() }()
	out := []teamMemberDTO{}
	for rows.Next() {
		var (
			m    teamMemberDTO
			name sql.NullString
		)
		if err := rows.Scan(&m.ID, &m.Email, &name); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan_member"})
			return
		}
		m.Name = name.String
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, out)
}

// teamRuntimeDTO is a read-only row for the team runtimes view: a runtime plus
// its owner's identity. Now that a task is assigned to a reviewer (a person),
// members want to see whether a teammate's runtime is online — but they can't
// operate it, so this carries no action affordances.
type teamRuntimeDTO struct {
	protocol.RuntimeState
	OwnerID    string `json:"owner_id"`
	OwnerName  string `json:"owner_name,omitempty"`
	OwnerEmail string `json:"owner_email"`
}

// handleListTeamRuntimes returns every registered runtime across all members,
// with live online status merged in. Read-only and org-wide (internal team
// tool); mutating runtimes is not exposed here.
func (s *Server) handleListTeamRuntimes(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT rt.id, rt.name, rt.hostname, rt.os, rt.arch, rt.status, rt.last_seen_at,
		       rt.user_id, u.email, u.name
		FROM runtimes rt
		JOIN users u ON u.id = rt.user_id
		ORDER BY u.email, rt.name`)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_team_runtimes"})
		return
	}
	defer func() { _ = rows.Close() }()
	out := []teamRuntimeDTO{}
	for rows.Next() {
		var (
			d                                   teamRuntimeDTO
			hostname, osStr, arch, status, seen sql.NullString
			ownerName                           sql.NullString
		)
		if err := rows.Scan(&d.RuntimeID, &d.Name, &hostname, &osStr, &arch, &status, &seen,
			&d.OwnerID, &d.OwnerEmail, &ownerName); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan_team_runtime"})
			return
		}
		d.Hostname = hostname.String
		d.OS = osStr.String
		d.Arch = arch.String
		d.Status = status.String
		d.LastSeenAt = seen.String
		d.OwnerName = ownerName.String
		// Merge live state: an open WS connection means online, with caps.
		if caps, online := s.hub.LiveRuntimeInfo(d.RuntimeID); online {
			d.Status = "online"
			d.Capabilities = caps
		}
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, out)
}

// notifyTaskReview posts a single "ready for review" card to the global team
// Teams channel when a task lands in review. The task's reviewers (if any) are
// @mentioned in the card so the right people get pinged. No-ops when no global
// webhook is configured.
func (s *Server) notifyTaskReview(taskID, taskTitle string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	url := s.appSetting(ctx, appKeyTeamsWebhook)
	if url == "" {
		slog.Debug("teams notify: no global webhook configured", "task", taskID)
		return
	}

	// Priority is a nullable column — many tasks (esp. GH watcher imports)
	// carry none. NullString passes empty through so the FactSet row drops.
	var priority sql.NullString
	_ = s.db.QueryRowContext(ctx, `SELECT priority FROM tasks WHERE id = ?`, taskID).Scan(&priority)

	msg := notify.ReviewMessage{
		Heading:  "📋 Task ready for review",
		Title:    taskTitle,
		Priority: priority.String,
		OpenURL:  s.cfg.DashboardURL + "/?task=" + taskID,
		Mentions: s.taskReviewerMentions(ctx, taskID),
	}
	slog.Info("teams notify: sending review card", "task", taskID, "reviewers", len(msg.Mentions))
	if err := notify.SendTeams(ctx, url, msg); err != nil {
		slog.Warn("teams webhook failed", "task", taskID, "err", err)
	}
}

// taskReviewerMentions returns the @mention target (display name + email) for
// the task's reviewer — the member who runs and reviews it. Returns nil when
// the reviewer is unset (e.g. the account was deleted).
func (s *Server) taskReviewerMentions(ctx context.Context, taskID string) []notify.Mention {
	var m notify.Mention
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(u.name, ''), u.email), u.email
		FROM tasks t
		JOIN users u ON u.id = t.reviewer_id
		WHERE t.id = ?`, taskID).Scan(&m.Name, &m.Email)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Warn("teams notify: load reviewer", "task", taskID, "err", err)
		}
		return nil
	}
	return []notify.Mention{m}
}
