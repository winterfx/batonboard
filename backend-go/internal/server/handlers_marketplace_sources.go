package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

type marketplaceSourceDTO struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	GitURL       string `json:"git_url"`
	Branch       string `json:"branch"`
	LastSyncedAt string `json:"last_synced_at,omitempty"`
	SyncStatus   string `json:"sync_status"`
	SyncError    string `json:"sync_error,omitempty"`
	LocalPath    string `json:"local_path,omitempty"`
	CreatedAt    string `json:"created_at"`
}

type createMarketplaceSourceReq struct {
	Type   string `json:"type"`
	GitURL string `json:"git_url"`
	Branch string `json:"branch"`
}

// marketplaceCloneTimeout caps a single server-side git clone/pull. Big repos
// that take longer than this should fail loudly rather than hang the HTTP
// request waiting for them.
const marketplaceCloneTimeout = 5 * time.Minute

func (s *Server) handleListMarketplaceSources(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	s.maybeSeedDefaultMarketplace(r.Context(), u.ID)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, name, type, git_url, branch, local_path, last_synced_at, sync_status, sync_error, created_at
		FROM marketplace_sources WHERE user_id = ? ORDER BY created_at DESC`, u.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_sources"})
		return
	}
	defer func() { _ = rows.Close() }()

	out := []marketplaceSourceDTO{}
	for rows.Next() {
		var d marketplaceSourceDTO
		var localPath, lastSynced, syncErr sql.NullString
		if err := rows.Scan(&d.ID, &d.Name, &d.Type, &d.GitURL, &d.Branch,
			&localPath, &lastSynced, &d.SyncStatus, &syncErr, &d.CreatedAt); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "scan_source"})
			return
		}
		d.LocalPath = localPath.String
		d.LastSyncedAt = lastSynced.String
		d.SyncError = syncErr.String
		out = append(out, d)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateMarketplaceSource(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	var req createMarketplaceSourceReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}
	req.GitURL = strings.TrimSpace(req.GitURL)
	req.Branch = strings.TrimSpace(req.Branch)
	if req.Type != "plugin" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "type must be plugin"})
		return
	}
	if req.GitURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "git_url required"})
		return
	}
	if req.Branch == "" {
		req.Branch = "main"
	}

	// The display name is the marketplace's own name (marketplace.json "name"),
	// resolved once the repo is cloned. Until then, seed a provisional label
	// from the repo URL so the sidebar isn't blank while the first sync runs.
	provisionalName := marketplaceRepoNameFromURL(req.GitURL)

	id := uuid.NewString()
	_, err := s.db.ExecContext(r.Context(), `
		INSERT INTO marketplace_sources (id, user_id, name, type, git_url, branch, sync_status)
		VALUES (?, ?, ?, ?, ?, ?, 'pending')`,
		id, u.ID, provisionalName, req.Type, req.GitURL, req.Branch)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "insert_source"})
		return
	}

	go s.syncSourceInBackground(u.ID, id, req.GitURL, req.Branch)

	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

func (s *Server) handleDeleteMarketplaceSource(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	id := chi.URLParam(r, "id")
	if !s.userOwnsMarketplaceSource(r.Context(), u.ID, id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "source_not_found"})
		return
	}
	// Best-effort: tell every runtime the user owns to drop this marketplace
	// from Claude CLI's global registry before we forget about it locally.
	// Otherwise the Install dialog would keep listing it via the daemon path
	// even though the sidebar no longer has the source. Errors are logged but
	// don't block the DB delete — sidebar truth wins.
	s.deregisterMarketplaceFromRuntimes(r.Context(), u.ID, id)

	_, _ = s.db.ExecContext(r.Context(), `DELETE FROM marketplace_sources WHERE id = ?`, id)
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
}

// deregisterMarketplaceFromRuntimes fans `claude plugin marketplace remove`
// out to every runtime the user owns. The marketplace might have been
// registered on any subset of them via prior plugin-install operations; we
// don't track that, so we ask all of them and rely on Claude's "not found"
// idempotency. Offline runtimes are silently skipped.
func (s *Server) deregisterMarketplaceFromRuntimes(ctx context.Context, userID, sourceID string) {
	var localPath, manifestJSON sql.NullString
	var sourceName string
	err := s.db.QueryRowContext(
		ctx,
		`SELECT name, local_path, manifest_json FROM marketplace_sources WHERE id = ?`, sourceID,
	).Scan(&sourceName, &localPath, &manifestJSON)
	if err != nil {
		return
	}
	// Derive the canonical marketplaceName from the manifest — that's the key
	// Claude uses internally. Fall back to the user-typed sidebar name when
	// the manifest is unreadable (best-effort: Claude may still match it, or
	// just return "not found" which we swallow).
	marketplaceName := strings.TrimSpace(sourceName)
	if manifest, mErr := sourceManifest(manifestJSON.String, localPath.String); mErr == nil && manifest.MarketplaceName != "" {
		marketplaceName = manifest.MarketplaceName
	}
	if marketplaceName == "" {
		return
	}

	rows, err := s.db.QueryContext(ctx, `SELECT id FROM runtimes WHERE user_id = ?`, userID)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	var runtimeIDs []string
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err == nil {
			runtimeIDs = append(runtimeIDs, rid)
		}
	}

	for _, rid := range runtimeIDs {
		rpcCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		var resp json.RawMessage
		rpcErr := s.hub.RPCWithTimeout(rpcCtx, rid,
			protocol.TypeReqMarketplaceRemove,
			protocol.ReqMarketplaceRemove{Name: marketplaceName},
			&resp, 60*time.Second)
		cancel()
		if rpcErr != nil {
			slog.Info("marketplace deregister: rpc failed (best-effort)",
				"runtime", rid, "marketplace", marketplaceName, "err", rpcErr)
		}
	}
}

func (s *Server) handleSyncMarketplaceSource(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	id := chi.URLParam(r, "id")
	if !s.userOwnsMarketplaceSource(r.Context(), u.ID, id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "source_not_found"})
		return
	}
	var gitURL, branch string
	err := s.db.QueryRowContext(
		r.Context(),
		`SELECT git_url, branch FROM marketplace_sources WHERE id = ?`, id,
	).Scan(&gitURL, &branch)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "source_not_found"})
		return
	}

	// A baked default marketplace ships inside the image; the pod may not be
	// able to clone its repo at runtime. "Sync" just re-points at the baked
	// path and re-reads its manifest — content refreshes with the next deploy.
	if bakedPath, ok := s.cfg.BakedMarketplaceFor(gitURL); ok {
		if _, mErr := readMarketplaceManifest(bakedPath); mErr != nil {
			s.execStatusUpdate(r.Context(), `
				UPDATE marketplace_sources SET sync_status='error', sync_error=? WHERE id=?`,
				mErr.Error(), id)
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "sync_failed", "message": mErr.Error()})
			return
		}
		s.markSourceSynced(r.Context(), id, bakedPath)
		writeJSON(w, http.StatusOK, map[string]string{"sync_status": "synced", "local_path": bakedPath})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), marketplaceCloneTimeout)
	defer cancel()
	slug := sourceSlug(gitURL)
	token := s.marketplaceCloneToken(ctx, u.ID, gitURL)
	localPath, err := s.cloneMarketplaceSource(ctx, gitURL, branch, slug, token)
	if err != nil {
		s.execStatusUpdate(r.Context(), `
			UPDATE marketplace_sources SET sync_status='error', sync_error=? WHERE id=?`,
			err.Error(), id)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "sync_failed", "message": err.Error()})
		return
	}
	manifest := s.markSourceSynced(r.Context(), id, localPath)

	// Fire-and-forget: refresh Claude CLI's plugin cache on every runtime
	// the user owns so that "Sync" doesn't just bump batonboard's
	// marketplace mirror — it also pulls down the latest SKILL.md / hooks
	// for any plugin already installed from this source. The shell-outs
	// run `claude plugin update` and can take minutes per plugin, so we
	// detach from the HTTP request: the dialog gets its green dot back
	// immediately, and the heavy lifting happens in the background.
	go s.updatePluginsFromSource(u.ID, id, manifest.MarketplaceName)

	writeJSON(w, http.StatusOK, map[string]string{"sync_status": "synced", "local_path": localPath})
}

// updatePluginsFromSource is the background half of handleSyncMarketplaceSource.
// marketplaceName is the canonical name from the just-synced manifest; empty
// (e.g. a plugin.json-only repo, or an unreadable manifest) skips the fan-out
// since Claude CLI has no marketplace to match plugins against. RPCs every
// online runtime owned by this user to run `claude plugin update` for plugins
// coming from that marketplace. Best-effort throughout — errors are logged but
// never propagated to the user, because the HTTP request has already returned
// by the time this runs.
func (s *Server) updatePluginsFromSource(userID, sourceID, marketplaceName string) {
	name := strings.TrimSpace(marketplaceName)
	if name == "" {
		slog.Info("marketplace update: skip — no canonical marketplace name", "source", sourceID)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM runtimes WHERE user_id = ?`, userID)
	if err != nil {
		slog.Warn("marketplace update: list runtimes failed", "source", sourceID, "err", err)
		return
	}
	var runtimeIDs []string
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err == nil {
			runtimeIDs = append(runtimeIDs, rid)
		}
	}
	_ = rows.Close()

	for _, rid := range runtimeIDs {
		var resp protocol.RespMarketplaceUpdate
		rpcErr := s.hub.RPCWithTimeout(ctx, rid,
			protocol.TypeReqMarketplaceUpdate,
			protocol.ReqMarketplaceUpdate{Marketplace: name},
			&resp, 10*time.Minute)
		if rpcErr != nil {
			slog.Info("marketplace update: rpc failed (best-effort)",
				"runtime", rid, "marketplace", name, "err", rpcErr)
			continue
		}
		slog.Info("marketplace update: complete",
			"runtime", rid, "marketplace", name,
			"updated", resp.Updated, "errors", resp.Errors)
	}
}

func (s *Server) handleListSourcePlugins(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	id := chi.URLParam(r, "id")
	if !s.userOwnsMarketplaceSource(r.Context(), u.ID, id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "source_not_found"})
		return
	}
	var syncStatus string
	var localPath, manifestJSON sql.NullString
	err := s.db.QueryRowContext(
		r.Context(),
		`SELECT sync_status, local_path, manifest_json FROM marketplace_sources WHERE id = ?`, id,
	).Scan(&syncStatus, &localPath, &manifestJSON)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "source_not_found"})
		return
	}
	if syncStatus != "synced" || (localPath.String == "" && manifestJSON.String == "") {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "source_not_synced"})
		return
	}

	manifest, err := sourceManifest(manifestJSON.String, localPath.String)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "read_failed", "message": err.Error()})
		return
	}
	writeRawJSON(w, manifest.Plugins)
}

// --- helpers ---------------------------------------------------------------

func (s *Server) userOwnsMarketplaceSource(ctx context.Context, userID, sourceID string) bool {
	var owner string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id FROM marketplace_sources WHERE id = ?`, sourceID).Scan(&owner)
	return err == nil && owner == userID
}

// execStatusUpdate runs a best-effort marketplace_sources status write. A
// failure is logged, not propagated: these update sync_status/sync_error
// after the caller's primary work is done, so there's nothing to roll back.
func (s *Server) execStatusUpdate(ctx context.Context, query string, args ...any) {
	if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
		slog.Warn("marketplace_sources status update failed", "err", err)
	}
}

// syncSourceInBackground clones (or pulls) a plugin source on the server
// host. Marketplace sources are user-scoped bookmarks — they don't belong on
// any particular daemon — so the canonical clone lives under
// <DataDir>/marketplace-cache/. userID resolves the per-user GitHub credential
// used to clone private GitHub Enterprise sources.
func (s *Server) syncSourceInBackground(userID, sourceID, gitURL, branch string) {
	bg := context.Background()
	s.execStatusUpdate(bg, `UPDATE marketplace_sources SET sync_status='syncing' WHERE id=?`, sourceID)

	ctx, cancel := context.WithTimeout(bg, marketplaceCloneTimeout)
	defer cancel()
	slug := sourceSlug(gitURL)
	token := s.marketplaceCloneToken(ctx, userID, gitURL)
	localPath, err := s.cloneMarketplaceSource(ctx, gitURL, branch, slug, token)
	if err != nil {
		s.execStatusUpdate(bg, `UPDATE marketplace_sources SET sync_status='error', sync_error=? WHERE id=?`, err.Error(), sourceID)
		return
	}
	s.markSourceSynced(bg, sourceID, localPath)
}

// markSourceSynced flips a source to synced and caches its parsed manifest in
// manifest_json. The DB copy — not the clone — is what readers prefer: the
// clone cache lives on ephemeral storage (emptyDir in int), so a pod restart
// wipes it while the DB row survives. A repo without a readable manifest still
// counts as synced (matching prior behavior); its manifest_json is cleared so
// plugins from an earlier sync don't linger after the repo dropped them. Also
// adopts the manifest's canonical name (marketplace.json "name") as the
// display name, leaving the URL-derived provisional name in place when there
// is none (e.g. plugin.json-only repos). Returns the parsed manifest (zero
// value when unreadable) so callers can reuse it without re-reading.
func (s *Server) markSourceSynced(ctx context.Context, sourceID, localPath string) marketplaceManifest {
	manifest, mErr := readMarketplaceManifest(localPath)
	var manifestJSON sql.NullString
	if mErr == nil {
		if enc, encErr := encodeMarketplaceManifest(manifest); encErr == nil {
			manifestJSON = sql.NullString{String: enc, Valid: true}
		}
	}
	s.execStatusUpdate(ctx, `
		UPDATE marketplace_sources
		SET sync_status='synced', sync_error=NULL, local_path=?, manifest_json=?,
		    last_synced_at=?
		WHERE id=?`, localPath, manifestJSON, db.NowISO(), sourceID)
	if name := strings.TrimSpace(manifest.MarketplaceName); name != "" {
		s.execStatusUpdate(ctx, `UPDATE marketplace_sources SET name=? WHERE id=?`, name, sourceID)
	}
	return manifest
}

// marketplaceCloneToken returns the credential to clone gitURL, or "" for an
// anonymous clone. It only resolves a token for GitHub Enterprise hosts (see
// gitHubEnterpriseHost) — the shared GitHub PAT stored in Settings is a GHE
// token, the same one the GitHub watcher uses. userID is unused (the token is
// team-wide now). The git_url stored in the DB stays credential-free; the
// token is used only at clone time.
func (s *Server) marketplaceCloneToken(ctx context.Context, _ string, gitURL string) string {
	if !gitHubEnterpriseHost(gitURL) {
		return ""
	}
	return s.decryptGitHubToken(ctx)
}

// decryptGitHubToken returns the shared GitHub PAT (decrypted), or "" when none
// is set, encryption is disabled (box nil), or decryption fails. Mirrors the
// github creds path in cmd/server's makeCredsLoader.
func (s *Server) decryptGitHubToken(ctx context.Context) string {
	if s.box == nil {
		return ""
	}
	enc := s.appSetting(ctx, appKeyGitHubEnc)
	if enc == "" {
		return ""
	}
	pt, derr := s.box.Decrypt(enc)
	if derr != nil {
		slog.Warn("marketplace clone: github token decrypt failed", "err", derr)
		return ""
	}
	return pt
}

func sourceSlug(gitURL string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(gitURL)))
	return hex.EncodeToString(sum[:8])
}
