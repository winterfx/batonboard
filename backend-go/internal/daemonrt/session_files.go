package daemonrt

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// LocateClaudeSession returns the path of the Claude session JSONL for
// sessionID on the daemon's host. Claude writes session transcripts to
// <projects-root>/<encoded-cwd>/<session-id>.jsonl where encoded-cwd
// replaces path separators with '-'.
//
// Search order:
//  1. Pocket home: <OPEN_TICKETS_CONFIG_DIR>/homes/claude/projects/
//  2. Real home fallback: ~/.claude/projects/
//
// Within each root we try the direct encoded path first, then a glob.
// Empty sessionID returns an error; we never want to glob the entire
// projects/ tree for a "*.jsonl" — that would yield non-deterministic results.
func LocateClaudeSession(sessionID, workingDir string) (string, error) {
	if sessionID == "" {
		return "", fmt.Errorf("empty session_id")
	}

	// --- pocket root (phase-1 sessions land here) ---
	if pocketBase, err := pkgHome("claude"); err == nil {
		pocketRoot := filepath.Join(pocketBase, "projects")
		if path, found := searchProjectsRoot(pocketRoot, sessionID, workingDir); found {
			return path, nil
		}
	}

	// --- real home fallback (pre-migration sessions) ---
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("user home: %w", err)
	}
	fallbackRoot := filepath.Join(home, ".claude", "projects")
	if path, found := searchProjectsRoot(fallbackRoot, sessionID, workingDir); found {
		return path, nil
	}

	// Build a pocket root string for the error message even if pkgHome failed.
	pocketDesc := "<pocket>/projects"
	if pocketBase, err := pkgHome("claude"); err == nil {
		pocketDesc = filepath.Join(pocketBase, "projects")
	}
	return "", fmt.Errorf("session %s not found under %s or %s", sessionID, pocketDesc, fallbackRoot)
}

// searchProjectsRoot looks for <sessionID>.jsonl inside projectsRoot.
// It tries the direct encoded-cwd path first, then a glob over all subdirs.
// Returns (path, true) on success, ("", false) if not found.
func searchProjectsRoot(projectsRoot, sessionID, workingDir string) (string, bool) {
	if workingDir != "" {
		encoded := strings.ReplaceAll(workingDir, string(filepath.Separator), "-")
		direct := filepath.Join(projectsRoot, encoded, sessionID+".jsonl")
		if _, err := os.Stat(direct); err == nil {
			return direct, true
		}
	}

	matches, err := filepath.Glob(filepath.Join(projectsRoot, "*", sessionID+".jsonl"))
	if err == nil && len(matches) > 0 {
		return matches[0], true
	}
	return "", false
}

// readSessionJSONL implements the resp body for req:read_session_jsonl.
// Always returns a non-nil response; daemon-side errors are reported
// via {OK:false, Error:<code>} so the server can surface them cleanly.
func readSessionJSONL(req protocol.ReqReadSessionJSONL) protocol.RespReadSessionJSONL {
	path, err := LocateClaudeSession(req.SessionID, req.WorkingDir)
	if err != nil {
		return protocol.RespReadSessionJSONL{OK: false, Error: "session_not_found"}
	}
	info, err := os.Stat(path)
	if err != nil {
		return protocol.RespReadSessionJSONL{OK: false, Error: "stat_failed"}
	}
	if info.Size() > protocol.MaxSessionJSONLBytes {
		return protocol.RespReadSessionJSONL{OK: false, Error: "file_too_large"}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return protocol.RespReadSessionJSONL{OK: false, Error: "read_failed"}
	}
	return protocol.RespReadSessionJSONL{OK: true, Content: data, Size: len(data)}
}
