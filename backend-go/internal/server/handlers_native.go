package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
)

// handleOpenURL opens an external link with the OS default handler (desktop
// build only). The Wails WebView silently drops target="_blank" clicks and
// custom-scheme navigations, so the SPA posts links here instead;
// {"available": false} tells it to keep normal anchor behavior (browser
// deployments, headless dev).
//
// Scheme allowlist: link hrefs can originate from model output, so only web
// URLs and the vscode:// deep links the SPA builds itself are ever handed to
// the OS — never file:, javascript:, or arbitrary app schemes.
func (s *Server) handleOpenURL(w http.ResponseWriter, r *http.Request) {
	if auth.UserFromContext(r.Context()) == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	if s.nativeOpenURL == nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false})
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&body); err != nil || body.URL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}
	u, err := url.Parse(body.URL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_url"})
		return
	}
	switch u.Scheme {
	case "http", "https", "vscode":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "scheme_not_allowed"})
		return
	}
	if err := s.nativeOpenURL(body.URL); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "open_failed", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true})
}
