package server

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/winterfx/batonboard/backend-go/internal/extbundle"
)

// extZipFolder is the top-level directory inside the zip, so unzipping yields a
// single folder the user points "Load unpacked" at.
const extZipFolder = "batonboard-extension"

// handleExtensionZip streams the browser extension as a zip, with config.js
// rewritten to point at this server — so the downloaded extension is ready to
// load with no manual configuration. Source is the embedded bundle (release
// builds, -tags embed_extension) or EXTENSION_DIR on disk (dev).
func (s *Server) handleExtensionZip(w http.ResponseWriter, r *http.Request) {
	src, ok := extbundle.FS()
	if !ok {
		if s.extensionDir == "" {
			http.Error(w, "extension bundle unavailable", http.StatusNotFound)
			return
		}
		if _, err := os.Stat(s.extensionDir); err != nil {
			slog.Warn("extension.zip requested but no bundle: binary has no embedded extension and EXTENSION_DIR is missing",
				"extension_dir", s.extensionDir,
				"hint", "use a release build (-tags embed_extension) or set EXTENSION_DIR")
			http.Error(w, "extension bundle unavailable", http.StatusNotFound)
			return
		}
		src = os.DirFS(s.extensionDir)
	}

	// Bake the full dashboard URL (origin + base path, e.g. .../kanban) — NOT
	// just the origin. The server mounts every route under BasePath (see
	// StripPrefix in Routes), so the extension must hit <host>/<base>/auth/token,
	// /api/tasks, etc. Stripping the path here 404s behind a base-path ingress.
	serverURL := strings.TrimRight(s.cfg.DashboardURL, "/")
	buf, err := buildExtensionZip(src, generateExtensionConfig(serverURL))
	if err != nil {
		slog.Error("build extension zip", "err", err)
		http.Error(w, "failed to build extension zip", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+extZipFolder+`.zip"`)
	_, _ = w.Write(buf.Bytes())
}

// generateExtensionConfig returns the config.js the bundled extension ships
// with — the single place the extension reads its server URL from. We overwrite
// whatever config.js is in the source so the download targets this server.
func generateExtensionConfig(serverURL string) string {
	return "'use strict'\n\n" +
		"// Generated at download time to point at the server you downloaded from.\n" +
		fmt.Sprintf("window.OK_SERVER_URL = %q\n", serverURL)
}

// buildExtensionZip zips every file in src under the extZipFolder prefix,
// substituting config.js with the generated content.
func buildExtensionZip(src fs.FS, configJS string) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	err := fs.WalkDir(src, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		fw, err := zw.Create(extZipFolder + "/" + path)
		if err != nil {
			return err
		}
		if path == "config.js" {
			_, err := io.WriteString(fw, configJS)
			return err
		}
		f, err := src.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		_, err = io.Copy(fw, f)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return &buf, nil
}
