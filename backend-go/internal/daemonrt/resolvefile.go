package daemonrt

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// maxWorkspaceWalkFiles bounds the tree walk so a huge checkout can't hang the
// daemon resolving one deep-link.
const maxWorkspaceWalkFiles = 200000

// errStopWalk is a sentinel to stop filepath.WalkDir early on an exact hit.
var errStopWalk = errors.New("stop")

// resolveWorkspaceFile resolves a path reference from transcript text to a real
// file under the task workspace. Strategy:
//  1. literal: <workspace>/<ref> (or ref itself if absolute) — if it exists, use it.
//  2. walk the workspace tree and match, in order of preference:
//     exact relative path == ref tail > longest relative-path suffix > basename.
//
// This makes the VS Code deep-link work even when the agent printed a path
// relative to a subdir, or an absolute path under a different root than the
// per-task workspace copy.
func resolveWorkspaceFile(req protocol.ReqResolveWorkspaceFile) protocol.RespResolveWorkspaceFile {
	workspace := strings.TrimSpace(req.Workspace)
	ref := strings.TrimSpace(req.Ref)
	if workspace == "" || ref == "" {
		return protocol.RespResolveWorkspaceFile{}
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return protocol.RespResolveWorkspaceFile{}
	}

	// 1. Literal candidate.
	lit := ref
	if !filepath.IsAbs(ref) {
		lit = filepath.Join(root, ref)
	}
	if fi, err := os.Stat(lit); err == nil && !fi.IsDir() {
		return protocol.RespResolveWorkspaceFile{Path: lit, Found: true}
	}

	// Build the relative tail we'll match on. If ref was an absolute path that
	// happens to sit under the workspace, strip that prefix; otherwise just
	// clean and de-root it so "/a/b/c.go" matches files ending in "a/b/c.go".
	tail := ref
	if rel, err := filepath.Rel(root, ref); err == nil && !strings.HasPrefix(rel, "..") {
		tail = rel
	}
	tail = strings.TrimLeft(filepath.ToSlash(filepath.Clean(tail)), "/")
	base := filepath.Base(ref)

	var exact, suffix, byBase string
	suffixSegs := 0
	count := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // skip unreadable entries, keep walking
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		count++
		if count > maxWorkspaceWalkFiles {
			return errStopWalk
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil //nolint:nilerr // unrelatable path; skip and keep walking
		}
		rel = filepath.ToSlash(rel)
		if tail != "" {
			if rel == tail {
				exact = p
				return errStopWalk
			}
			if strings.HasSuffix(rel, "/"+tail) {
				if segs := strings.Count(tail, "/") + 1; segs > suffixSegs {
					suffixSegs = segs
					suffix = p
				}
			}
		}
		if byBase == "" && filepath.Base(rel) == base {
			byBase = p
		}
		return nil
	})

	switch {
	case exact != "":
		return protocol.RespResolveWorkspaceFile{Path: exact, Found: true}
	case suffix != "":
		return protocol.RespResolveWorkspaceFile{Path: suffix, Found: true}
	case byBase != "":
		return protocol.RespResolveWorkspaceFile{Path: byBase, Found: true}
	}
	return protocol.RespResolveWorkspaceFile{}
}
