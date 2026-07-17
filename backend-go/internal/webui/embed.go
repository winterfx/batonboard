//go:build embed_ui

package webui

import (
	"embed"
	"io/fs"
	"log/slog"
)

// dist holds the built SPA. The release build copies frontend/dist here
// before compiling with -tags embed_ui (the directory is gitignored and
// only exists at release time). `all:` includes dotfiles/underscore files
// some bundlers emit.
//
//go:embed all:dist
var dist embed.FS

func init() {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		slog.Error("webui: failed to sub embedded dist", "err", err)
		return
	}
	assets = sub
}
