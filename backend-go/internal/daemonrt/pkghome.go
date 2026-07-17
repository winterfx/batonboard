package daemonrt

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/winterfx/batonboard/backend-go/internal/daemoncli"
)

// pkgHome returns the daemon-owned harness home ("pocket") for the given
// harness, e.g. <config-dir>/homes/claude. All plugin downloads AND runtime
// sessions for that harness live here — the daemon host user's real
// ~/.claude / ~/.codex are never read or written. The dir is created 0o700
// (it can carry marketplace snapshots and, later, seeded provider config).
func pkgHome(harness string) (string, error) {
	credPath, err := daemoncli.Path()
	if err != nil {
		return "", fmt.Errorf("resolve config dir: %w", err)
	}
	// daemoncli.Path() returns the credentials *file* path; Dir() gives the
	// daemon's config root. If Path() ever returns a directory instead, this
	// would silently resolve one level too high.
	dir := filepath.Join(filepath.Dir(credPath), "homes", harness)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create pocket home: %w", err)
	}
	return dir, nil
}
