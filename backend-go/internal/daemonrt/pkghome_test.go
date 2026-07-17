package daemonrt

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPkgHomeHonorsConfigDirOverride(t *testing.T) {
	base := t.TempDir()
	t.Setenv("OPEN_TICKETS_CONFIG_DIR", base)

	got, err := pkgHome("claude")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(base, "homes", "claude")
	if got != want {
		t.Fatalf("pkgHome = %q, want %q", got, want)
	}
	info, err := os.Stat(got)
	if err != nil || !info.IsDir() {
		t.Fatalf("dir not created: %v", err)
	}
}
