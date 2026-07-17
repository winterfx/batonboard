package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
)

func TestInstallScript(t *testing.T) {
	srv := httptest.NewServer(newRoutes(t, &config.Config{
		ServerURL: "https://kanban.example.com/kanban",
	}))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/install.sh")
	if err != nil {
		t.Fatalf("GET /install.sh: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /install.sh = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/x-shellscript") {
		t.Errorf("Content-Type = %q, want text/x-shellscript", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	// The server URL (with base path) must be baked in so the daemon pairs
	// against the right origin.
	if !strings.Contains(string(body), "https://kanban.example.com/kanban") {
		t.Errorf("install.sh missing server URL; got:\n%s", body)
	}
	if !strings.Contains(string(body), "/dl/daemon/$os/$arch") {
		t.Errorf("install.sh missing download URL pattern")
	}
}

func TestDaemonDownload(t *testing.T) {
	dist := t.TempDir()
	if err := os.WriteFile(filepath.Join(dist, "batonboard-daemon-linux-amd64"), []byte("BINARY"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newRoutes(t, &config.Config{DaemonDistDir: dist}))
	t.Cleanup(srv.Close)

	// present target → 200 + bytes
	resp, err := http.Get(srv.URL + "/dl/daemon/linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "BINARY" {
		t.Errorf("download = %d %q, want 200 BINARY", resp.StatusCode, body)
	}

	// unsupported os/arch → 404 (also guards path traversal)
	resp2, err := http.Get(srv.URL + "/dl/daemon/windows/amd64")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Errorf("windows target = %d, want 404", resp2.StatusCode)
	}

	// supported target but missing file → 404
	resp3, err := http.Get(srv.URL + "/dl/daemon/darwin/arm64")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusNotFound {
		t.Errorf("missing darwin binary = %d, want 404", resp3.StatusCode)
	}
}

// With no DaemonDistDir configured (e.g. local dev), downloads report 503 but
// the install script still renders.
func TestDaemonDownloadUnavailable(t *testing.T) {
	srv := httptest.NewServer(newRoutes(t, &config.Config{}))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/dl/daemon/linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("download w/o dist dir = %d, want 503", resp.StatusCode)
	}
}
