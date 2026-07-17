package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/go-chi/chi/v5"
)

// installScriptTmpl is the POSIX-sh installer served at /install.sh. It detects
// the caller's OS/arch, downloads the matching daemon binary from this server
// (%[1]s = SERVER_URL, already including any base path), installs it, and
// prints the pairing command. Kept dependency-free (sh + curl) so
// `curl … | bash` works on a bare machine.
const installScriptTmpl = `#!/bin/sh
# batonboard daemon installer.
set -eu

SERVER="%[1]s"

os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m)
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "batonboard: unsupported architecture: $arch" >&2; exit 1 ;;
esac
case "$os" in
  linux|darwin) ;;
  *) echo "batonboard: unsupported OS: $os" >&2; exit 1 ;;
esac

url="$SERVER/dl/daemon/$os/$arch"

if [ -n "${BINDIR:-}" ]; then
  bindir="$BINDIR"
elif [ -w /usr/local/bin ] 2>/dev/null; then
  bindir="/usr/local/bin"
else
  bindir="$HOME/.local/bin"
fi
mkdir -p "$bindir"
dest="$bindir/batonboard-daemon"

echo "batonboard: downloading daemon ($os/$arch) from $url"
curl -fsSL "$url" -o "$dest.tmp"
chmod +x "$dest.tmp"
mv "$dest.tmp" "$dest"
echo "batonboard: installed $dest"

case ":$PATH:" in
  *":$bindir:"*) ;;
  *) echo "batonboard: note: $bindir is not on your PATH" >&2 ;;
esac

echo
echo "Next: pair this machine as a runtime —"
echo "  batonboard-daemon run --server $SERVER"
echo
echo "That runs in the foreground (it holds a live connection). To keep it"
echo "running in the background after you close the terminal:"
echo "  nohup batonboard-daemon run --server $SERVER >~/.batonboard/daemon.log 2>&1 &"
echo "  # logs: tail -f ~/.batonboard/daemon.log   stop: pkill -f batonboard-daemon"
`

// daemonTargets is the allow-list of {os}/{arch} the download endpoint serves.
// It both gates path traversal and documents what the image ships.
var daemonTargets = map[string]map[string]bool{
	"linux":  {"amd64": true, "arm64": true},
	"darwin": {"amd64": true, "arm64": true},
}

// handleInstallScript renders the daemon installer, baking in this server's
// public URL (with base path) so the downloaded daemon pairs against the right
// origin. Public (no auth) so `curl <server>/install.sh | bash` just works.
func (s *Server) handleInstallScript(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = fmt.Fprintf(w, installScriptTmpl, s.cfg.ServerURL)
}

// handleDaemonDownload serves a cross-compiled daemon binary by os/arch from
// DaemonDistDir. The os/arch allow-list prevents path traversal.
func (s *Server) handleDaemonDownload(w http.ResponseWriter, r *http.Request) {
	goos := chi.URLParam(r, "os")
	goarch := chi.URLParam(r, "arch")
	if !daemonTargets[goos][goarch] {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": "unsupported_target", "os": goos, "arch": goarch,
		})
		return
	}
	if s.cfg.DaemonDistDir == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "daemon_dist_unavailable",
			"hint":  "this server build ships no daemon binaries (DAEMON_DIST_DIR unset)",
		})
		return
	}
	name := fmt.Sprintf("batonboard-daemon-%s-%s", goos, goarch)
	path := filepath.Join(s.cfg.DaemonDistDir, name)
	if info, err := os.Stat(path); err != nil || info.IsDir() {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error": "daemon_binary_missing", "target": goos + "/" + goarch,
		})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="batonboard-daemon"`)
	http.ServeFile(w, r, path)
}
