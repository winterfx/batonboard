package daemonrt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Test 1: session file lives in the pocket home — must be found first.
func TestLocateClaudeSession_PocketFound(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("OPEN_TICKETS_CONFIG_DIR", tmpDir)

	sessionID := "abc123"
	workingDir := "/some/work/dir"
	encoded := strings.ReplaceAll(workingDir, string(filepath.Separator), "-")

	// Pocket path: <OPEN_TICKETS_CONFIG_DIR>/homes/claude/projects/<encoded>/<sid>.jsonl
	// pkgHome("claude") returns <OPEN_TICKETS_CONFIG_DIR>/homes/claude (derived from
	// daemoncli.Path() which resolves to <OPEN_TICKETS_CONFIG_DIR>/creds.json).
	pocketProjectsDir := filepath.Join(tmpDir, "homes", "claude", "projects", encoded)
	if err := os.MkdirAll(pocketProjectsDir, 0o700); err != nil {
		t.Fatalf("setup: %v", err)
	}
	wantPath := filepath.Join(pocketProjectsDir, sessionID+".jsonl")
	if err := os.WriteFile(wantPath, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}

	got, err := LocateClaudeSession(sessionID, workingDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != wantPath {
		t.Errorf("got %q, want %q", got, wantPath)
	}
}

// Test 2: searchProjectsRoot helper — direct path hit.
func TestSearchProjectsRoot_DirectHit(t *testing.T) {
	root := t.TempDir()
	sessionID := "sess999"
	workingDir := "/project/foo"
	encoded := strings.ReplaceAll(workingDir, string(filepath.Separator), "-")

	dir := filepath.Join(root, encoded)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("setup: %v", err)
	}
	wantPath := filepath.Join(dir, sessionID+".jsonl")
	if err := os.WriteFile(wantPath, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}

	got, found := searchProjectsRoot(root, sessionID, workingDir)
	if !found {
		t.Fatal("expected found=true")
	}
	if got != wantPath {
		t.Errorf("got %q, want %q", got, wantPath)
	}
}

// Test 3: searchProjectsRoot helper — glob fallback when cwd does not match.
func TestSearchProjectsRoot_GlobFallback(t *testing.T) {
	root := t.TempDir()
	sessionID := "glob42"

	// Place file under a different encoded subdir than the one we'll pass.
	dir := filepath.Join(root, "-other-project")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("setup: %v", err)
	}
	wantPath := filepath.Join(dir, sessionID+".jsonl")
	if err := os.WriteFile(wantPath, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}

	// Pass a different workingDir so direct path misses; glob should catch it.
	got, found := searchProjectsRoot(root, sessionID, "/some/other/path")
	if !found {
		t.Fatal("expected found=true via glob")
	}
	if got != wantPath {
		t.Errorf("got %q, want %q", got, wantPath)
	}
}

// Test 4: empty sessionID returns an error immediately.
func TestLocateClaudeSession_EmptySessionID(t *testing.T) {
	_, err := LocateClaudeSession("", "/some/dir")
	if err == nil {
		t.Fatal("expected error for empty sessionID, got nil")
	}
}

// Test 5: session not in pocket, not in fallback → not found error.
func TestLocateClaudeSession_NotFound(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("OPEN_TICKETS_CONFIG_DIR", tmpDir)

	_, err := LocateClaudeSession("nonexistent-session", "/some/dir")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}
