package server

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

// reportPreviewEntry holds a rendered HTML report keyed by a one-shot token.
// Blob: URLs are blocked in WKWebView (Wails desktop), so the SPA renders the
// HTML, POSTs it here, and then opens the returned http:// URL — which
// WKWebView handles fine.
type reportPreviewEntry struct {
	html    []byte
	expires time.Time
}

var (
	reportPreviewsMu sync.Mutex
	reportPreviews   = map[string]reportPreviewEntry{}
)

// handleStoreReportPreview accepts a rendered HTML body, stashes it under a
// random token for 5 minutes, and returns {"token": "<hex>"}.
func (s *Server) handleStoreReportPreview(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 15<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	token := hex.EncodeToString(raw[:])

	reportPreviewsMu.Lock()
	// Lazy sweep: evict any stale entries while we hold the lock.
	now := time.Now()
	for k, v := range reportPreviews {
		if now.After(v.expires) {
			delete(reportPreviews, k)
		}
	}
	reportPreviews[token] = reportPreviewEntry{html: body, expires: now.Add(5 * time.Minute)}
	reportPreviewsMu.Unlock()

	// Desktop mode: write the HTML to a temp file and open it with the OS
	// default browser. This bypasses WKWebView's block on blob:/window.open.
	native := false
	if s.nativeOpenFile != nil {
		tmpPath := filepath.Join(os.TempDir(), "batonboard-report-"+token+".html")
		if err := os.WriteFile(tmpPath, body, 0o600); err != nil {
			slog.Warn("preview: write temp file", "err", err)
		} else if err := s.nativeOpenFile(tmpPath); err != nil {
			slog.Warn("preview: open temp file", "err", err)
		} else {
			native = true
		}
	}

	writeJSON(w, http.StatusCreated, map[string]any{"token": token, "native": native})
}

// handleGetReportPreview serves the stashed HTML once; the entry is deleted on
// first read (one-shot token).
func (s *Server) handleGetReportPreview(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")

	reportPreviewsMu.Lock()
	entry, ok := reportPreviews[token]
	if ok {
		delete(reportPreviews, token)
	}
	reportPreviewsMu.Unlock()

	if !ok || time.Now().After(entry.expires) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html;charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(entry.html)
}
