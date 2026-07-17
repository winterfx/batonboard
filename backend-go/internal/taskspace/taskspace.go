// Package taskspace owns the per-task workspace lifecycle on the daemon.
//
// An agent is a pure manifest now — it has no base directory on disk. Each
// task gets its own workspace (deterministic, derived from the task id) so two
// concurrent claude runs don't stomp on each other's git index, node_modules,
// dev server ports, etc.
//
// Prepare builds the workspace from nothing: it mkdirs the directory. The
// operator's standing role is written into <workspace>/CLAUDE.md by WriteRole.
// Plugin delivery is session-only via --plugin-dir (ResolvePluginDirs on the
// daemon resolves the pocket-home cache path; no project-scope install, no
// installed_plugins.json writes). See docs/design-docs/2026-07-10-codex-plugin-capabilities-design.md.
//
// Cleanup is symmetric: the daemon calls UninstallProjectPlugins (legacy
// cleanup for workspaces that pre-date the --plugin-dir migration) then
// rm -rf's the directory. Called from the task archive / delete flow.
package taskspace

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// dataRoot is the daemon-owned root that holds per-task workspaces. Mirrors
// the ~/.batonboard tree the dir-browser already treats as batonboard-owned.
func dataRoot() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".batonboard")
	}
	return filepath.Join(os.TempDir(), "batonboard")
}

// ComputePath returns the deterministic per-task workspace directory, owned by
// the daemon and keyed solely by the task id (~/.batonboard/tasks/<taskID>).
// Keying on the task id alone means chat/retry re-derive the same directory,
// and the daemon reports the absolute path back to the server via a status
// task_event for UI deep-links.
//
//	taskID=abc12345 → ~/.batonboard/tasks/abc12345
func ComputePath(taskID string) string {
	return filepath.Join(dataRoot(), "tasks", taskID)
}

// WriteRole appends the operator's standing instructions to <dir>/CLAUDE.md as
// an `## Agent Role` section. No-op when role is empty or the heading is
// already present (idempotent across dispatches). The daemon writes the role
// into the task workspace after Prepare so it's in place before claude starts.
func WriteRole(dir, role string) error {
	role = strings.TrimSpace(role)
	if role == "" {
		return nil
	}
	claudePath := filepath.Join(dir, "CLAUDE.md")
	existing, err := os.ReadFile(claudePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read CLAUDE.md: %w", err)
	}
	if strings.Contains(string(existing), "## Agent Role") {
		return nil
	}
	block := strings.Join([]string{
		"## Agent Role",
		"",
		role,
		"",
		"Treat this section as the operator's standing instructions for this",
		"agent — apply it to every task in this workspace unless a specific",
		"task explicitly overrides it.",
		"",
	}, "\n")
	body := append([]byte{}, existing...)
	var sep string
	if len(body) > 0 && !strings.HasSuffix(string(body), "\n\n") {
		if strings.HasSuffix(string(body), "\n") {
			sep = "\n"
		} else {
			sep = "\n\n"
		}
	}
	body = append(body, []byte(sep+block)...)
	if err := os.WriteFile(claudePath, body, 0o644); err != nil {
		return fmt.Errorf("write CLAUDE.md: %w", err)
	}
	return nil
}

// Prepare creates the task workspace if needed. Idempotent: a workspace that
// already exists is left alone (used by chat/retry, which re-enter Prepare on
// every dispatch). Plugin delivery is session-only via --plugin-dir injected
// at run time — Prepare never writes plugin-related settings files.
func Prepare(taskDir, taskID string) error {
	if taskDir == "" || taskID == "" {
		return errors.New("taskspace: taskDir and taskID required")
	}

	// Idempotency: existing workspace = already prepared.
	if info, err := os.Stat(taskDir); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("taskspace: %s exists but is not a directory", taskDir)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat task dir: %w", err)
	}

	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		return fmt.Errorf("mkdir task workspace: %w", err)
	}

	slog.Info("task workspace prepared", "task", taskID, "task_dir", taskDir)
	return nil
}

// Cleanup removes the task workspace directory. Safe to call when the
// workspace doesn't exist (no-op) — that's how archive on a legacy
// NULL-workspace_path task behaves.
func Cleanup(taskDir, taskID string) error {
	if taskDir == "" {
		return nil
	}
	if err := os.RemoveAll(taskDir); err != nil {
		return fmt.Errorf("rm task dir: %w", err)
	}
	slog.Info("task workspace cleaned", "task", taskID, "task_dir", taskDir)
	return nil
}

// IsUnder reports whether p is inside (or equal to) parent. Used by
// callers that want to defensively reject cleanup paths that aren't
// shaped like a task workspace.
func IsUnder(parent, p string) bool {
	pa, err := filepath.Abs(parent)
	if err != nil {
		return false
	}
	pp, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(pa, pp)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Attachment is one user-uploaded file to place into the workspace. Kept as a
// local pair (not the protocol struct) so taskspace stays protocol-agnostic.
type Attachment struct {
	Name string
	Data []byte
}

// sanitizeAttachmentName reduces an uploaded filename to a safe basename:
// path components are stripped (no ../ escapes), control characters and
// path separators are replaced, and an empty result falls back to "file".
func sanitizeAttachmentName(name string) string {
	base := filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	for _, r := range base {
		switch {
		case r < 0x20, r == '/', r == '\\', r == ':':
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), ". ")
	if out == "" {
		return "file"
	}
	return out
}

// WriteAttachments writes user-uploaded files into <dir>/attachments/ and
// returns their workspace-relative paths (for the prompt trailer). Name
// collisions within one call are deduped with a numeric prefix; re-delivery
// of the same name across dispatches overwrites (same content → no-op).
func WriteAttachments(dir string, atts []Attachment) ([]string, error) {
	if len(atts) == 0 {
		return nil, nil
	}
	attDir := filepath.Join(dir, "attachments")
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir attachments: %w", err)
	}
	seen := map[string]bool{}
	rels := make([]string, 0, len(atts))
	for i, a := range atts {
		name := sanitizeAttachmentName(a.Name)
		if seen[name] {
			name = fmt.Sprintf("%d-%s", i+1, name)
		}
		seen[name] = true
		if err := os.WriteFile(filepath.Join(attDir, name), a.Data, 0o644); err != nil {
			return rels, fmt.Errorf("write attachment %s: %w", name, err)
		}
		rels = append(rels, filepath.Join("attachments", name))
	}
	return rels, nil
}
