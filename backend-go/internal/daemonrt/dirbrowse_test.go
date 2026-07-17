package daemonrt

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

func newBrowser(t *testing.T, roots ...string) *DirBrowser {
	t.Helper()
	b := &DirBrowser{}
	for _, r := range roots {
		abs, _ := filepath.Abs(r)
		b.rootsAbs = append(b.rootsAbs, filepath.Clean(abs))
	}
	return b
}

func TestListDirRoots(t *testing.T) {
	tmp := t.TempDir()
	b := newBrowser(t, tmp)
	resp := b.ListDir(protocol.ReqListDir{Path: ""})
	if len(resp.Roots) != 1 || resp.Roots[0] != filepath.Clean(tmp) {
		t.Fatalf("roots: %+v", resp.Roots)
	}
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
}

func TestListDirEntriesAndSorting(t *testing.T) {
	tmp := t.TempDir()
	mustMkdir(t, tmp, "alpha")
	mustMkdir(t, tmp, "Beta")
	mustWrite(t, filepath.Join(tmp, "readme.md"), "hi")
	mustMkdir(t, tmp, ".hidden") // should be skipped
	b := newBrowser(t, tmp)

	resp := b.ListDir(protocol.ReqListDir{Path: tmp})
	if resp.Error != "" {
		t.Fatalf("error: %s", resp.Error)
	}
	got := make([]string, 0, len(resp.Entries))
	for _, e := range resp.Entries {
		got = append(got, e.Name)
	}
	want := []string{"alpha", "Beta", "readme.md"}
	if !equalSlice(got, want) {
		t.Fatalf("entries = %v, want %v", got, want)
	}
}

func TestListDirRejectsOutsideRoots(t *testing.T) {
	tmp := t.TempDir()
	b := newBrowser(t, tmp)
	resp := b.ListDir(protocol.ReqListDir{Path: "/etc"})
	if resp.Error == "" {
		t.Fatalf("expected error for /etc, got entries=%+v", resp.Entries)
	}
}

func TestListDirRejectsPathTraversal(t *testing.T) {
	tmp := t.TempDir()
	b := newBrowser(t, tmp)
	resp := b.ListDir(protocol.ReqListDir{Path: tmp + "/../etc"})
	if resp.Error == "" {
		t.Fatalf("expected error for traversal, got %+v", resp)
	}
}

func TestValidateDirOK(t *testing.T) {
	tmp := t.TempDir()
	mustMkdir(t, tmp, "ws")
	b := newBrowser(t, tmp)
	resp := b.ValidateDir(protocol.ReqValidateDir{Path: filepath.Join(tmp, "ws")})
	if !resp.OK {
		t.Fatalf("expected OK, got %+v", resp)
	}
}

func TestValidateDirRejectsNonexistent(t *testing.T) {
	tmp := t.TempDir()
	b := newBrowser(t, tmp)
	resp := b.ValidateDir(protocol.ReqValidateDir{Path: filepath.Join(tmp, "nope")})
	if resp.OK {
		t.Fatalf("expected reject, got %+v", resp)
	}
}

func TestValidateDirRejectsOutsideRoots(t *testing.T) {
	tmp := t.TempDir()
	b := newBrowser(t, tmp)
	resp := b.ValidateDir(protocol.ReqValidateDir{Path: "/tmp"})
	if resp.OK {
		t.Fatalf("expected reject, got %+v", resp)
	}
}

func TestListDirEmptyRootsIsDisabled(t *testing.T) {
	b := &DirBrowser{}
	resp := b.ListDir(protocol.ReqListDir{Path: ""})
	if resp.Error == "" {
		t.Fatalf("expected disabled error")
	}
}

func mustMkdir(t *testing.T, parent, name string) {
	t.Helper()
	if err := os.Mkdir(filepath.Join(parent, name), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", name, err)
	}
}

func mustWrite(t *testing.T, p, data string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func equalSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
