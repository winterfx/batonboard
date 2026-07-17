package server

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"

	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/db"
)

// maybeSeedDefaultMarketplace inserts each org-hosted default marketplace into
// this user's marketplace_sources so the Install dialog is populated without
// anyone typing a git URL — and without the server ever cloning them. Each
// repo's content is baked into the image (cfg.DefaultMarketplaces[].BakedPath);
// we point the row's local_path straight at it and mark it 'synced'. This
// avoids any runtime clone from the pod (whose network may not reach the
// repo host). The git_url is still recorded so daemons (whose network can
// reach it) can clone it at plugin-install time.
//
// Called from handleListMarketplaceSources, which the SPA hits on every
// Capabilities panel load — covering both new and pre-existing accounts.
//
// Best-effort: any failure is logged and the list request proceeds.
func (s *Server) maybeSeedDefaultMarketplace(ctx context.Context, userID string) {
	for _, mp := range s.cfg.DefaultMarketplaces {
		s.seedOneDefaultMarketplace(ctx, userID, mp.URL, mp.BakedPath)
	}
}

// seedOneDefaultMarketplace seeds a single baked marketplace for one user.
// Seeding is once per (user, URL), tracked in user_seeded_marketplaces: a user
// who deletes the source stays unseeded until that row is cleared. The claim is
// an atomic INSERT-OR-IGNORE, so concurrent loads can't double-insert.
func (s *Server) seedOneDefaultMarketplace(ctx context.Context, userID, gitURL, bakedPath string) {
	gitURL = strings.TrimSpace(gitURL)
	bakedPath = strings.TrimSpace(bakedPath)
	if gitURL == "" || bakedPath == "" {
		return
	}
	// Only seed when the baked content is actually present and parseable —
	// local builds ship an empty marketplace dir (just .gitkeep), in which
	// case there's nothing to surface.
	manifest, err := readMarketplaceManifest(bakedPath)
	if err != nil {
		slog.Debug("default marketplace seed: no baked manifest, skipping", "path", bakedPath, "err", err)
		return
	}

	// Atomic claim: only the request that actually inserts the (user, url) row
	// does the seed. A 0-row result means already seeded (or a concurrent
	// request claimed it).
	res, err := s.db.ExecContext(ctx, s.dialect.InsertOrIgnore()+`
		INTO user_seeded_marketplaces (user_id, git_url, seeded_at)
		VALUES (?, ?, ?)`,
		userID, gitURL, db.NowISO())
	if err != nil {
		slog.Warn("default marketplace seed: claim failed", "user", userID, "url", gitURL, "err", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}

	// The user may have added the same repo by hand before seeding ran. Keep
	// their row; the claim above still records the URL as seeded.
	var existing int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM marketplace_sources WHERE user_id = ? AND git_url = ?`,
		userID, gitURL).Scan(&existing); err == nil && existing > 0 {
		return
	}

	name := strings.TrimSpace(manifest.MarketplaceName)
	if name == "" {
		name = marketplaceRepoNameFromURL(gitURL)
	}
	var manifestJSON sql.NullString
	if enc, encErr := encodeMarketplaceManifest(manifest); encErr == nil {
		manifestJSON = sql.NullString{String: enc, Valid: true}
	}
	id := uuid.NewString()
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO marketplace_sources
			(id, user_id, name, type, git_url, branch, local_path, manifest_json, sync_status, last_synced_at)
		VALUES (?, ?, ?, 'plugin', ?, 'main', ?, ?, 'synced', ?)`,
		id, userID, name, gitURL, bakedPath, manifestJSON, db.NowISO())
	if err != nil {
		slog.Warn("default marketplace seed: insert failed", "user", userID, "url", gitURL, "err", err)
		// Release the claim so the next list request retries instead of the
		// user being permanently marked seeded with no source row.
		_, _ = s.db.ExecContext(ctx, `
			DELETE FROM user_seeded_marketplaces WHERE user_id = ? AND git_url = ?`,
			userID, gitURL)
		return
	}
	slog.Info("default marketplace seeded (baked)", "user", userID, "url", gitURL, "path", bakedPath)
}
