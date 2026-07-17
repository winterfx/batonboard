package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
)

func newRoutes(t *testing.T, cfg *config.Config) http.Handler {
	t.Helper()
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	cfg.DBDriver = "sqlite"
	if cfg.DashboardURL == "" {
		cfg.DashboardURL = "http://localhost"
	}
	return New(cfg, conn).Routes()
}

// With BASE_PATH set, the app serves under the prefix, health is ALSO reachable
// at root (for kubelet probes), and a bare base redirects to base+"/".
func TestRoutesBasePath(t *testing.T) {
	srv := httptest.NewServer(newRoutes(t, &config.Config{BasePath: "/kanban"}))
	t.Cleanup(srv.Close)

	for _, p := range []string{"/api/health", "/kanban/api/health"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", p, resp.StatusCode)
		}
	}

	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(srv.URL + "/kanban")
	if err != nil {
		t.Fatalf("GET /kanban: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("GET /kanban = %d, want 301", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/kanban/" {
		t.Errorf("GET /kanban redirect = %q, want /kanban/", loc)
	}
}

// Default (no base path): health at root, unchanged behavior.
func TestRoutesNoBasePath(t *testing.T) {
	srv := httptest.NewServer(newRoutes(t, &config.Config{}))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/api/health")
	if err != nil {
		t.Fatalf("GET /api/health: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /api/health = %d, want 200", resp.StatusCode)
	}
}
