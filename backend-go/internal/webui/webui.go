// Package webui optionally embeds the built SPA into the server binary.
//
// The actual embedding is gated behind the `embed_ui` build tag (see
// embed.go) so a plain `go build ./...` / `go test ./...` never needs the
// frontend to be built. Release builds run `go build -tags embed_ui`
// after copying frontend/dist into internal/webui/dist — then FS() returns
// the embedded assets and the server serves the UI from memory, no
// external dist directory required.
//
// Without the tag, FS() returns (nil,false) and the server falls back to
// serving from FRONTEND_DIR on disk (the dev path).
package webui

import "io/fs"

// assets is set by embed.go's init when built with -tags embed_ui.
var assets fs.FS

// FS returns the embedded SPA filesystem and whether it is present.
func FS() (fs.FS, bool) { return assets, assets != nil }
