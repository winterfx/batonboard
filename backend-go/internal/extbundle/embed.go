//go:build embed_extension

package extbundle

import (
	"embed"
	"io/fs"
	"log/slog"
)

// dist holds the browser-extension source. The release build copies the repo's
// extension/ dir here before compiling with -tags embed_extension (the
// directory is gitignored and only exists at build time). `all:` includes
// dotfiles some tools emit.
//
//go:embed all:dist
var dist embed.FS

func init() {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		slog.Error("extbundle: failed to sub embedded dist", "err", err)
		return
	}
	assets = sub
}
