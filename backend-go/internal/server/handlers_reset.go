package server

import (
	"net/http"
	"os"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// handleReset wipes everything belonging to the current user — a clean
// "start over". It:
//   - deletes the cached archive report files for the user's tasks,
//   - tells the user's daemons to forget their local credentials and exit
//     (so the revoked pairing doesn't leave them stuck with stale creds),
//   - deletes the user row, which cascades away sessions (→ logout),
//     runtimes, daemon_tokens, agents, tasks, messages, watchers and
//     marketplace_sources. Global app_settings are team-wide and survive.
//
// After this the SPA's next /api/me is 401 and the browser lands on the
// login screen; logging back in with the same email starts fresh.
func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	ctx := r.Context()

	// 1. Remove cached archive transcripts — keyed by task id, so collect
	//    ids before the cascade drops the tasks. Best-effort.
	if s.cfg.ArchiveDir != "" {
		if rows, err := s.db.QueryContext(ctx, `SELECT id FROM tasks WHERE user_id = ?`, u.ID); err == nil {
			var ids []string
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil {
					ids = append(ids, id)
				}
			}
			_ = rows.Close()
			for _, id := range ids {
				_ = os.Remove(s.archiveJSONLPath(id))
			}
		}
	}

	// 2. Tell the user's daemons to drop their local credentials and exit.
	//    Best-effort: offline daemons just don't get the message (their
	//    token is revoked by the cascade below either way).
	if rows, err := s.db.QueryContext(ctx, `SELECT id FROM runtimes WHERE user_id = ?`, u.ID); err == nil {
		var runtimeIDs []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				runtimeIDs = append(runtimeIDs, id)
			}
		}
		_ = rows.Close()
		for _, rid := range runtimeIDs {
			_ = s.hub.SendToRuntime(ctx, rid, protocol.TypeForgetCredentials, struct{}{})
		}
	}

	// 3. Delete the user — FK cascades remove everything else (and the
	//    session, which logs the browser out).
	if _, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, u.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "reset_failed", "message": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
