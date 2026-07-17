package taskspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareCreatesEmptyWorkspace(t *testing.T) {
	tmp := t.TempDir()
	taskID := "task1"
	taskDir := filepath.Join(tmp, "tasks", taskID)

	if err := Prepare(taskDir, taskID); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	info, err := os.Stat(taskDir)
	if err != nil {
		t.Fatalf("task dir missing: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("task dir is not a directory")
	}
}

func TestPrepareIsIdempotent(t *testing.T) {
	tmp := t.TempDir()
	taskID := "task2"
	taskDir := filepath.Join(tmp, "tasks", taskID)

	if err := Prepare(taskDir, taskID); err != nil {
		t.Fatalf("first Prepare: %v", err)
	}
	// Mutate task workspace; second Prepare must not clobber.
	marker := filepath.Join(taskDir, "marker.txt")
	if err := os.WriteFile(marker, []byte("kept"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(taskDir, taskID); err != nil {
		t.Fatalf("second Prepare: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("idempotent Prepare wiped task content: %v", err)
	}
}

func TestPrepareRejectsNonDir(t *testing.T) {
	tmp := t.TempDir()
	file := filepath.Join(tmp, "task-as-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Prepare(file, "x"); err == nil {
		t.Fatalf("expected failure when task path exists as a file")
	}
}

func TestPrepareRequiresArgs(t *testing.T) {
	if err := Prepare("", "tid"); err == nil {
		t.Errorf("expected error for empty taskDir")
	}
	if err := Prepare("/tmp/x", ""); err == nil {
		t.Errorf("expected error for empty taskID")
	}
}

func TestCleanupRemovesEverything(t *testing.T) {
	tmp := t.TempDir()
	taskID := "task3"
	taskDir := filepath.Join(tmp, "tasks", taskID)

	if err := Prepare(taskDir, taskID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Cleanup(taskDir, taskID); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(taskDir); !os.IsNotExist(err) {
		t.Fatalf("task dir not removed: %v", err)
	}
}

func TestCleanupHandlesMissingTaskDir(t *testing.T) {
	tmp := t.TempDir()
	if err := Cleanup(filepath.Join(tmp, "never-existed"), "tid"); err != nil {
		t.Fatalf("Cleanup on missing dir should be no-op: %v", err)
	}
}

func TestComputePath(t *testing.T) {
	got := ComputePath("abc12345")
	if filepath.Base(got) != "abc12345" || filepath.Base(filepath.Dir(got)) != "tasks" {
		t.Errorf("ComputePath(abc12345) = %q, want .../tasks/abc12345", got)
	}
}

func TestWriteRole(t *testing.T) {
	dir := t.TempDir()
	if err := WriteRole(dir, "Be careful."); err != nil {
		t.Fatalf("WriteRole: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	if err != nil {
		t.Fatalf("read CLAUDE.md: %v", err)
	}
	if !strings.Contains(string(body), "## Agent Role") || !strings.Contains(string(body), "Be careful.") {
		t.Fatalf("role block missing: %q", body)
	}
	// Idempotent: second call must not duplicate the heading.
	if err := WriteRole(dir, "Be careful."); err != nil {
		t.Fatal(err)
	}
	body2, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	if strings.Count(string(body2), "## Agent Role") != 1 {
		t.Fatalf("role heading duplicated: %q", body2)
	}
	// Empty role = no-op (no file created in a fresh dir).
	d2 := t.TempDir()
	if err := WriteRole(d2, "  "); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d2, "CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatalf("empty role should not create CLAUDE.md")
	}
}

func TestIsUnder(t *testing.T) {
	if !IsUnder("/a/b", "/a/b/c") {
		t.Errorf("/a/b/c should be under /a/b")
	}
	if IsUnder("/a/b", "/a/d") {
		t.Errorf("/a/d should not be under /a/b")
	}
	if !IsUnder("/a/b", "/a/b") {
		t.Errorf("identical path should be considered under")
	}
}

func TestWriteAttachments(t *testing.T) {
	dir := t.TempDir()
	rels, err := WriteAttachments(dir, []Attachment{
		{Name: "shot.png", Data: []byte("img")},
		{Name: "../../evil.sh", Data: []byte("nope")},
		{Name: "shot.png", Data: []byte("dupe")},
		{Name: "", Data: []byte("anon")},
	})
	if err != nil {
		t.Fatalf("WriteAttachments: %v", err)
	}
	want := []string{
		filepath.Join("attachments", "shot.png"),
		filepath.Join("attachments", "evil.sh"),
		filepath.Join("attachments", "3-shot.png"),
		filepath.Join("attachments", "file"),
	}
	if len(rels) != len(want) {
		t.Fatalf("got %d rels, want %d: %v", len(rels), len(want), rels)
	}
	for i, w := range want {
		if rels[i] != w {
			t.Errorf("rel[%d] = %q, want %q", i, rels[i], w)
		}
		if _, err := os.Stat(filepath.Join(dir, rels[i])); err != nil {
			t.Errorf("attachment %s not written: %v", rels[i], err)
		}
	}
	// The path-traversal name must not have escaped the workspace.
	if _, err := os.Stat(filepath.Join(dir, "..", "..", "evil.sh")); err == nil {
		t.Error("path traversal escaped the workspace")
	}
	// Empty input is a no-op.
	if rels, err := WriteAttachments(dir, nil); err != nil || rels != nil {
		t.Errorf("nil input: got %v, %v", rels, err)
	}
}
