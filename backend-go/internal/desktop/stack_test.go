package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAugmentPath covers the Finder-launch case: launchd hands GUI apps the
// minimal system PATH, and the in-process daemon then probes zero agent CLIs.
func TestAugmentPath(t *testing.T) {
	sep := string(os.PathListSeparator)
	t.Setenv("PATH", "/usr/bin"+sep+"/bin"+sep+"/usr/sbin"+sep+"/sbin")

	augmentPath()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	got := os.Getenv("PATH")
	parts := strings.Split(got, sep)
	for _, want := range []string{
		"/usr/bin", // original entries preserved, still first
		"/opt/homebrew/bin",
		"/usr/local/bin",
		filepath.Join(home, ".local", "bin"),
	} {
		if !contains(parts, want) {
			t.Errorf("PATH missing %q after augment: %s", want, got)
		}
	}
	if parts[0] != "/usr/bin" {
		t.Errorf("augment must append, not prepend; PATH starts with %q", parts[0])
	}

	// Idempotent: a second call must not duplicate entries.
	augmentPath()
	parts = strings.Split(os.Getenv("PATH"), sep)
	seen := map[string]int{}
	for _, p := range parts {
		seen[p]++
		if seen[p] > 1 {
			t.Errorf("duplicate PATH entry %q after second augment", p)
		}
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
