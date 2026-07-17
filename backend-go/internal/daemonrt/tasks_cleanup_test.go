package daemonrt

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/taskspace"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// TestCleanupWorkspaceGuard covers the rm -rf path guard: the derived
// ~/.batonboard/tasks/<id> path is authoritative, and the server-sent hint is
// honoured only when it stays inside the tasks root. A hint pointing at a real
// user directory (legacy rows, corrupted events) or at the tasks root itself
// must be refused — cleanup falls back to the derived path.
func TestCleanupWorkspaceGuard(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	runner := &taskRunner{}

	mkdir := func(p string) {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(filepath.Join(p, "f.txt"), []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	exists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}

	t.Run("hint outside tasks root is refused, derived path still cleaned", func(t *testing.T) {
		project := filepath.Join(home, "real-project")
		mkdir(project)
		derived := taskspace.ComputePath("tsk-a")
		mkdir(derived)

		runner.CleanupWorkspace(protocol.CleanupTaskWorkspace{
			TaskID:            "tsk-a",
			TaskWorkspacePath: project,
		})

		if !exists(project) {
			t.Fatal("hint outside tasks root was removed — guard failed")
		}
		if exists(derived) {
			t.Fatal("derived workspace should have been removed")
		}
	})

	t.Run("hint equal to tasks root is refused", func(t *testing.T) {
		derived := taskspace.ComputePath("tsk-b")
		mkdir(derived)
		sibling := taskspace.ComputePath("tsk-other")
		mkdir(sibling)
		tasksRoot := filepath.Dir(derived)

		runner.CleanupWorkspace(protocol.CleanupTaskWorkspace{
			TaskID:            "tsk-b",
			TaskWorkspacePath: tasksRoot,
		})

		if !exists(sibling) {
			t.Fatal("tasks root hint was honoured — sibling workspaces wiped")
		}
		if exists(derived) {
			t.Fatal("derived workspace should have been removed")
		}
	})

	t.Run("hint inside tasks root is honoured", func(t *testing.T) {
		hint := taskspace.ComputePath("tsk-c-moved")
		mkdir(hint)

		runner.CleanupWorkspace(protocol.CleanupTaskWorkspace{
			TaskID:            "tsk-c",
			TaskWorkspacePath: hint,
		})

		if exists(hint) {
			t.Fatal("in-root hint should have been removed")
		}
	})

	t.Run("empty task id is a no-op", func(t *testing.T) {
		project := filepath.Join(home, "another-project")
		mkdir(project)
		runner.CleanupWorkspace(protocol.CleanupTaskWorkspace{TaskWorkspacePath: project})
		if !exists(project) {
			t.Fatal("empty task id must not remove anything")
		}
	})
}
