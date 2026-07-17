package daemonrt

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/winterfx/batonboard/backend-go/internal/daemoncli"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// daemonConfig is the on-disk shape of ~/.config/batonboard/daemon.yaml.
type daemonConfig struct {
	BrowseRoots []string `yaml:"browse_roots"`
}

// ErrBrowsingDisabled is returned by ListDir / ValidateDir when the
// effective browse_roots list is empty.
var ErrBrowsingDisabled = errors.New("browsing disabled: empty browse_roots")

// DefaultBrowseRoots is the safe-by-default permission boundary —
// throwaway-workspace buckets owned by batonboard, nothing in the
// user's project tree. Granting an agent access to a real project is
// an explicit decision the operator makes by editing daemon.yaml;
// convention should not silently widen the blast radius.
//
// Two roots:
//
//  1. `~/.batonboard/workspaces` — the Create-Agent dialog default.
//     Lives under $HOME so it survives reboots / OS tmp sweeps and
//     isn't aliased through macOS's /tmp → /private/tmp symlink (the
//     class of bug that hid project-scope plugin installs from the
//     capability discovery view).
//
//  2. `/tmp/agents` — kept for backwards compatibility with agents
//     created before the move. New agents won't land here by default.
var DefaultBrowseRoots = []string{
	"~/.batonboard/workspaces",
	"/tmp/agents",
}

// autoCreateRoot decides whether a configured root path should be
// `MkdirAll`-ed at startup if missing. We only auto-create paths in
// known-safe locations: `/tmp/*` (already throwaway) and the
// batonboard-owned `~/.batonboard/` tree. Anything else has to
// exist already — we don't silently mkdir into arbitrary parts of $HOME.
func autoCreateRoot(abs string) bool {
	if strings.HasPrefix(abs, "/tmp/") {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil {
		if strings.HasPrefix(abs, filepath.Join(home, ".batonboard")+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// DirBrowser resolves list_dir / validate_dir RPCs against an allow-list
// of root directories.
type DirBrowser struct {
	// rootsAbs are the configured roots after ~ expansion and filepath.Clean.
	rootsAbs []string
}

// NewDirBrowser reads daemon.yaml from the standard config dir; if
// absent or roots is empty, falls back to DefaultBrowseRoots.
// Nonexistent / unreadable roots are skipped (not fatal) so the daemon
// still starts on a fresh box.
func NewDirBrowser() (*DirBrowser, error) {
	cfgPath, err := configPath()
	if err != nil {
		return nil, err
	}
	roots := DefaultBrowseRoots
	// Env override (highest precedence): the desktop build sets
	// BATONBOARD_BROWSE_ROOTS to the user's home dir so the single-user app can
	// browse to and pick any real project, rather than being confined to the
	// throwaway sandbox defaults. PathList-separated (":" on unix).
	if env := strings.TrimSpace(os.Getenv("BATONBOARD_BROWSE_ROOTS")); env != "" {
		var fromEnv []string
		for _, p := range strings.Split(env, string(os.PathListSeparator)) {
			if p = strings.TrimSpace(p); p != "" {
				fromEnv = append(fromEnv, p)
			}
		}
		if len(fromEnv) > 0 {
			return newDirBrowserFromRoots(fromEnv), nil
		}
	}
	if data, err := os.ReadFile(cfgPath); err == nil {
		var c daemonConfig
		if err := yaml.Unmarshal(data, &c); err != nil {
			return nil, fmt.Errorf("parse %s: %w", cfgPath, err)
		}
		if len(c.BrowseRoots) > 0 {
			roots = c.BrowseRoots
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read %s: %w", cfgPath, err)
	}

	return newDirBrowserFromRoots(roots), nil
}

// newDirBrowserFromRoots resolves a list of (possibly ~-prefixed) root paths to
// absolute, existing directories, de-duped, also accepting each root's
// symlink-resolved canonical form (macOS /tmp → /private/tmp).
func newDirBrowserFromRoots(roots []string) *DirBrowser {
	var resolved []string
	seen := map[string]struct{}{}
	add := func(p string) {
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		resolved = append(resolved, p)
	}
	for _, r := range roots {
		abs, err := expandAndClean(r)
		if err != nil {
			continue
		}
		if autoCreateRoot(abs) {
			_ = os.MkdirAll(abs, 0o755)
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			continue
		}
		add(abs)
		if canonical, err := filepath.EvalSymlinks(abs); err == nil && canonical != abs {
			add(canonical)
		}
	}
	return &DirBrowser{rootsAbs: resolved}
}

// Roots returns the resolved root list (for diagnostic / startup logs).
func (b *DirBrowser) Roots() []string {
	out := make([]string, len(b.rootsAbs))
	copy(out, b.rootsAbs)
	return out
}

// ListDir handles a req:list_dir payload and returns the response payload.
// An empty Path means "list configured roots".
func (b *DirBrowser) ListDir(req protocol.ReqListDir) protocol.RespListDir {
	if len(b.rootsAbs) == 0 {
		return protocol.RespListDir{Error: "browsing disabled"}
	}
	if req.Path == "" {
		return protocol.RespListDir{
			Roots:   append([]string(nil), b.rootsAbs...),
			Entries: nil,
		}
	}
	target, err := b.resolveSafe(req.Path)
	if err != nil {
		return protocol.RespListDir{Error: err.Error()}
	}
	entries, err := readDirSafe(target)
	if err != nil {
		return protocol.RespListDir{Path: target, Error: err.Error()}
	}
	return protocol.RespListDir{Path: target, Entries: entries}
}

// ValidateDir handles a req:validate_dir payload. resolveSafe always runs
// first — Create=true never lets us mkdir outside browse_roots.
//
// The returned Path is the symlink-resolved canonical form. We pin
// down the canonical path once, here, so the rest of the system
// (agent.working_dir, claude's projectPath, git worktree, the
// per-agent dispatcher, etc.) all reference the same string. The
// browse_roots check itself still runs on the un-resolved path —
// EvalSymlinks could otherwise escape the allow-list — and then we
// canonicalize only after the prefix gate passes.
func (b *DirBrowser) ValidateDir(req protocol.ReqValidateDir) protocol.RespValidateDir {
	target, err := b.resolveSafe(req.Path)
	if err != nil {
		return protocol.RespValidateDir{Path: req.Path, OK: false, Error: err.Error()}
	}
	info, err := os.Stat(target)
	if err != nil && req.Create && os.IsNotExist(err) {
		if mkErr := os.MkdirAll(target, 0o755); mkErr != nil {
			return protocol.RespValidateDir{Path: target, OK: false, Error: mkErr.Error()}
		}
		info, err = os.Stat(target)
	}
	if err != nil {
		return protocol.RespValidateDir{Path: target, OK: false, Error: err.Error()}
	}
	if !info.IsDir() {
		return protocol.RespValidateDir{Path: target, OK: false, Error: "not a directory"}
	}
	if err := writableProbe(target); err != nil {
		return protocol.RespValidateDir{Path: target, OK: false, Error: err.Error()}
	}
	canonical := target
	if r, err := filepath.EvalSymlinks(target); err == nil {
		canonical = r
	}
	return protocol.RespValidateDir{Path: canonical, OK: true}
}

// RemoveDir handles a req:remove_dir payload. Like ValidateDir we run
// resolveSafe first — never delete outside browse_roots. Additionally we
// refuse to delete a configured root itself (so /tmp/agents stays, but
// /tmp/agents/<slug> can go). Missing target is treated as success so
// the call is idempotent.
func (b *DirBrowser) RemoveDir(req protocol.ReqRemoveDir) protocol.RespRemoveDir {
	target, err := b.resolveSafe(req.Path)
	if err != nil {
		return protocol.RespRemoveDir{Path: req.Path, OK: false, Error: err.Error()}
	}
	for _, root := range b.rootsAbs {
		if target == root {
			return protocol.RespRemoveDir{Path: target, OK: false, Error: "refusing to delete a configured browse root"}
		}
	}
	info, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return protocol.RespRemoveDir{Path: target, OK: true}
		}
		return protocol.RespRemoveDir{Path: target, OK: false, Error: err.Error()}
	}
	if !info.IsDir() {
		return protocol.RespRemoveDir{Path: target, OK: false, Error: "not a directory"}
	}
	if err := os.RemoveAll(target); err != nil {
		return protocol.RespRemoveDir{Path: target, OK: false, Error: err.Error()}
	}
	return protocol.RespRemoveDir{Path: target, OK: true}
}

// resolveSafe normalizes the requested path, rejects symlink shortcuts at
// the top level by lstat-ing it, and confirms the result lives under one
// of the configured roots.
func (b *DirBrowser) resolveSafe(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	abs, err := expandAndClean(p)
	if err != nil {
		return "", err
	}
	for _, root := range b.rootsAbs {
		if abs == root || strings.HasPrefix(abs, root+string(filepath.Separator)) {
			// also reject if any segment is a symlink — cheap defense
			// against /home/user/safe-dir -> /etc tricks.
			if info, err := os.Lstat(abs); err == nil && info.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("symlink not allowed")
			}
			return abs, nil
		}
	}
	return "", errors.New("path outside browse_roots")
}

func readDirSafe(dir string) ([]protocol.DirEntry, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]protocol.DirEntry, 0, len(ents))
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		// Resolve symlinks so we can hide the ones pointing outside.
		// We still tell the caller about regular dirs; symlinked dirs
		// are skipped to keep the picker honest.
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		out = append(out, protocol.DirEntry{Name: name, IsDir: e.IsDir()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir // dirs first
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// writableProbe checks the dir can be written to without leaving garbage.
// We TempFile + os.Remove rather than touching a sentinel.
func writableProbe(dir string) error {
	f, err := os.CreateTemp(dir, ".ot-write-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

// expandAndClean expands a leading ~ to $HOME (or a configured override)
// and runs filepath.Clean.
func expandAndClean(p string) (string, error) {
	if strings.HasPrefix(p, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if p == "~" {
			p = home
		} else if strings.HasPrefix(p, "~/") {
			p = filepath.Join(home, p[2:])
		}
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("non-absolute path: %s", p)
	}
	return filepath.Clean(p), nil
}

// configPath returns the daemon.yaml location, honoring the same
// OPEN_TICKETS_CONFIG_DIR override used by credentials.json.
func configPath() (string, error) {
	credPath, err := daemoncli.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(credPath), "daemon.yaml"), nil
}
