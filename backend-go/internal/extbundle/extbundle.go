// Package extbundle optionally embeds the browser-extension source into the
// server binary so the server can hand it out as a downloadable zip from
// GET /extension.zip — the same self-contained, single-binary story as the SPA
// (see internal/webui).
//
// The actual embedding is gated behind the `embed_extension` build tag (see
// embed.go) so a plain `go build ./...` / `go test ./...` never needs the
// extension staged. Release builds run `go build -tags embed_extension` after
// copying the repo's extension/ dir into internal/extbundle/dist — then FS()
// returns the embedded files and the server zips them on the fly.
//
// Without the tag, FS() returns (nil,false) and the server falls back to
// zipping from EXTENSION_DIR on disk (the dev path).
package extbundle

import "io/fs"

// assets is set by embed.go's init when built with -tags embed_extension.
var assets fs.FS

// FS returns the embedded extension filesystem and whether it is present.
func FS() (fs.FS, bool) { return assets, assets != nil }
