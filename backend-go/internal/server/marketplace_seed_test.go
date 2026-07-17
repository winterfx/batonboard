package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
)

// writeBakedManifest creates a minimal baked marketplace dir with a
// marketplace.json, returning its path for use as a DefaultMarketplace BakedPath.
func writeBakedManifest(t *testing.T, name string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".claude-plugin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := `{"name":"` + name + `","plugins":[{"name":"p1","description":"d"}]}`
	if err := os.WriteFile(filepath.Join(dir, "marketplace.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return root
}

// TestSeedBakedDefaultMarketplace proves the baked-seed contract: a synced
// row pointing at the baked path is inserted once, repeats are no-ops, the
// row carries the manifest name, and no clone is attempted.
func TestSeedBakedDefaultMarketplace(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	const url = "https://github.example.com/example-org/claude-workflow-shared"
	baked := writeBakedManifest(t, "vosg-marketplace")
	s := New(&config.Config{
		DBDriver: "sqlite",
		DataDir:  t.TempDir(),
		DefaultMarketplaces: []config.DefaultMarketplace{
			{URL: url, BakedPath: baked},
		},
	}, conn)
	ctx := context.Background()

	if _, err := conn.Exec(`INSERT INTO users (id, email, oauth_sub) VALUES ('u1','a@x','local:a@x')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	count := func() (n int, name, localPath, status string) {
		row := conn.QueryRow(
			`SELECT COUNT(*) FROM marketplace_sources WHERE user_id='u1' AND git_url=?`, url,
		)
		if err := row.Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		_ = conn.QueryRow(
			`SELECT name, local_path, sync_status FROM marketplace_sources WHERE user_id='u1' AND git_url=? LIMIT 1`, url,
		).Scan(&name, &localPath, &status)
		return n, name, localPath, status
	}

	s.maybeSeedDefaultMarketplace(ctx, "u1")
	n, name, localPath, status := count()
	if n != 1 {
		t.Fatalf("after seed: %d rows, want 1", n)
	}
	if name != "vosg-marketplace" {
		t.Errorf("name = %q, want vosg-marketplace (from manifest)", name)
	}
	if localPath != baked {
		t.Errorf("local_path = %q, want baked path %q", localPath, baked)
	}
	if status != "synced" {
		t.Errorf("sync_status = %q, want synced", status)
	}

	// Idempotent.
	s.maybeSeedDefaultMarketplace(ctx, "u1")
	if n, _, _, _ := count(); n != 1 {
		t.Fatalf("after second seed: %d rows, want 1", n)
	}

	// Deletion is respected (not re-seeded while the claim row stands).
	if _, err := conn.Exec(`DELETE FROM marketplace_sources WHERE user_id='u1'`); err != nil {
		t.Fatalf("delete: %v", err)
	}
	s.maybeSeedDefaultMarketplace(ctx, "u1")
	if n, _, _, _ := count(); n != 0 {
		t.Fatalf("after delete+reload: %d rows, want 0", n)
	}
}

// TestSeedMultipleDefaultMarketplaces proves several baked marketplaces are
// each seeded independently into one user, and that they remain idempotent.
func TestSeedMultipleDefaultMarketplaces(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	const urlA = "https://github.example.com/example-org/claude-workflow-shared"
	const urlB = "https://github.example.com/example-org/another-marketplace"
	bakedA := writeBakedManifest(t, "mp-a")
	bakedB := writeBakedManifest(t, "mp-b")
	s := New(&config.Config{
		DBDriver: "sqlite",
		DataDir:  t.TempDir(),
		DefaultMarketplaces: []config.DefaultMarketplace{
			{URL: urlA, BakedPath: bakedA},
			{URL: urlB, BakedPath: bakedB},
		},
	}, conn)
	ctx := context.Background()

	if _, err := conn.Exec(`INSERT INTO users (id, email, oauth_sub) VALUES ('u1','a@x','local:a@x')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	total := func() (n int) {
		if err := conn.QueryRow(
			`SELECT COUNT(*) FROM marketplace_sources WHERE user_id='u1'`,
		).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	s.maybeSeedDefaultMarketplace(ctx, "u1")
	if got := total(); got != 2 {
		t.Fatalf("after seed: %d rows, want 2 (one per marketplace)", got)
	}
	// Both URLs present, each pointing at its own baked path.
	for _, tc := range []struct{ url, baked string }{{urlA, bakedA}, {urlB, bakedB}} {
		var lp string
		if err := conn.QueryRow(
			`SELECT local_path FROM marketplace_sources WHERE user_id='u1' AND git_url=?`, tc.url,
		).Scan(&lp); err != nil {
			t.Fatalf("lookup %s: %v", tc.url, err)
		}
		if lp != tc.baked {
			t.Errorf("%s local_path = %q, want %q", tc.url, lp, tc.baked)
		}
	}

	// Idempotent across both.
	s.maybeSeedDefaultMarketplace(ctx, "u1")
	if got := total(); got != 2 {
		t.Fatalf("after second seed: %d rows, want 2", got)
	}
}

// TestSeedBakedSkippedWhenNoManifest proves seeding is a no-op when the baked
// path has no manifest (local builds ship an empty marketplace dir).
func TestSeedBakedSkippedWhenNoManifest(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	s := New(&config.Config{
		DBDriver: "sqlite",
		DataDir:  t.TempDir(),
		DefaultMarketplaces: []config.DefaultMarketplace{
			{
				URL:       "https://github.example.com/example-org/claude-workflow-shared",
				BakedPath: t.TempDir(), // empty dir, no .claude-plugin
			},
		},
	}, conn)
	if _, err := conn.Exec(`INSERT INTO users (id, email, oauth_sub) VALUES ('u1','a@x','local:a@x')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	s.maybeSeedDefaultMarketplace(context.Background(), "u1")

	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM marketplace_sources`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("%d rows, want 0 (no manifest -> no seed)", n)
	}
	// And the claim must not be recorded, so a later deploy with content seeds.
	var claims int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM user_seeded_marketplaces WHERE user_id='u1'`).Scan(&claims); err != nil {
		t.Fatalf("count claims: %v", err)
	}
	if claims != 0 {
		t.Errorf("user_seeded_marketplaces rows = %d, want 0 (claim not taken)", claims)
	}
}
