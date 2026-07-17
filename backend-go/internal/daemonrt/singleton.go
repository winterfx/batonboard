package daemonrt

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// acquireSingleton takes an exclusive, non-blocking advisory lock keyed by the
// (server, runtimeID) pair this daemon is about to connect with. Two daemons
// pointed at the same server with the same runtime would otherwise supersede
// each other's WS connection on the server in an endless loop — each reconnect
// kicks the other off, cancelling whatever task was mid-flight. The lock makes
// a second local instance refuse to start instead.
//
// Keyed by (server, runtime) rather than globally so a machine can still run
// one daemon per server (e.g. a local dev server and a remote one) at once.
// Returns a release func to call on shutdown.
func acquireSingleton(server, runtimeID string) (release func(), err error) {
	dir, err := lockDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("lock dir: %w", err)
	}
	sum := sha256.Sum256([]byte(server + "\x00" + runtimeID))
	path := filepath.Join(dir, "daemon-"+hex.EncodeToString(sum[:8])+".lock")

	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf(
			"another batonboard-daemon is already running for %s — stop it first (lock held: %s)",
			server, path,
		)
	}
	// Record our pid for diagnostics (best-effort; the flock is what matters).
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(fmt.Sprintf("%d\n", os.Getpid())), 0)

	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		_ = os.Remove(path)
	}, nil
}

// lockDir mirrors daemoncli's credentials directory (honoring XDG_CONFIG_HOME)
// so the daemon's runtime state lives in one place.
func lockDir() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("home dir: %w", err)
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "batonboard"), nil
}
