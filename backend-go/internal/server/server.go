// Package server wires HTTP handlers to chi and serves the SPA. P1 ships
// just /auth/* (login/callback/logout via internal/auth) and a single
// authenticated /api/me. Routes for runtimes, agents, tasks etc. land in
// later phases.
package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/daemonws"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/internal/pairing"
	"github.com/winterfx/batonboard/backend-go/internal/secretbox"
	"github.com/winterfx/batonboard/backend-go/internal/webui"
)

// Server bundles the long-lived dependencies the HTTP handlers share.
type Server struct {
	cfg         *config.Config
	db          *sql.DB
	auth        *auth.Service
	pairing     *pairing.Service
	hub         *daemonws.Hub
	dispatch    *dispatcher
	convOrch    *convOrchestrator
	teamTok     *teamTokens
	dialect     db.Dialect
	frontendDir string
	// extensionDir is the on-disk browser-extension source, used by
	// GET /extension.zip when the binary has no embedded bundle (dev builds).
	extensionDir string
	// box encrypts per-user API tokens at rest. nil when ENCRYPTION_KEY is
	// unset — handlers that need it return encryption_not_configured.
	box *secretbox.Box

	// nativeDirPicker, when set, opens a native OS folder picker and returns the
	// chosen absolute path ("" if cancelled). Only the Wails desktop build wires
	// it (it owns the GUI); headless/web leave it nil and the endpoint reports
	// unavailable. Used by chat mode's "Browse…" to pick a real project.
	nativeDirPicker func(ctx context.Context) (string, error)

	// nativeOpenFile, when set, opens a local file path with the OS default
	// application (e.g. macOS `open`). The Wails desktop build wires this so
	// report HTML can be opened in the system browser, bypassing WKWebView's
	// block on blob: and window.open.
	nativeOpenFile func(path string) error

	// nativeOpenURL, when set, opens an external URL with the OS default
	// handler (browser, editor). The Wails desktop build wires it because
	// WKWebView silently drops target="_blank" clicks and custom-scheme
	// navigations; headless/web leave it nil and the endpoint reports
	// unavailable so the SPA keeps normal anchor behavior.
	nativeOpenURL func(url string) error
}

// SetNativeDirPicker wires the OS folder picker. Called by the desktop (Wails)
// build after Start; nil-safe everywhere else.
func (s *Server) SetNativeDirPicker(fn func(ctx context.Context) (string, error)) {
	s.nativeDirPicker = fn
}

// SetNativeOpenFile wires the OS file opener. Called by the desktop (Wails)
// build after Start; nil-safe everywhere else.
func (s *Server) SetNativeOpenFile(fn func(path string) error) {
	s.nativeOpenFile = fn
}

// SetNativeOpenURL wires the OS URL opener. Called by the desktop (Wails)
// build after Start; nil-safe everywhere else.
func (s *Server) SetNativeOpenURL(fn func(url string) error) {
	s.nativeOpenURL = fn
}

// Hub exposes the daemonws.Hub so cmd/server can start its watchdog.
func (s *Server) Hub() *daemonws.Hub { return s.hub }

// Box exposes the secret encryption helper (nil when ENCRYPTION_KEY is unset)
// so cmd/server's creds loader can decrypt per-user tokens.
func (s *Server) Box() *secretbox.Box { return s.box }

// NotifyAgent wakes the per-agent dispatcher. Exposed so the watcher
// runner (which lives outside this package) can kick off auto_start
// tasks without importing dispatcher internals.
func (s *Server) NotifyAgent(agentID, userID string) { s.dispatch.Notify(agentID, userID) }

// BootstrapQueues recovers from a server crash and primes the
// per-agent dispatcher.
//
// Two responsibilities:
//
//  1. Reset any task left in `running`. When the server's WS
//     connection to a daemon dies (server crash being the obvious
//     way), the daemon's per-conn ctx cancels and its in-flight
//     claude subprocesses are killed — see daemonrt/client.go's
//     sessCtx. So at startup nothing is actually executing anywhere,
//     and rolling those rows back to `todo` is safe. Without this
//     they'd be stuck forever: the dispatcher's busy guard would
//     refuse to claim any other todo on the same agent.
//
//  2. Nudge the dispatcher for every agent that has a pending todo so
//     imports that happened before the restart don't sit waiting for
//     the next user action.
func (s *Server) BootstrapQueues(ctx context.Context) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE tasks
		SET status='todo',
		    started_at=NULL,
		    finished_at=NULL,
		    conclusion=NULL,
		    agent_session_id=NULL,
		    updated_at=?
		WHERE status='running'`, db.NowISO())
	if err != nil {
		slog.Warn("bootstrap: reset running", "err", err)
	} else if n, _ := res.RowsAffected(); n > 0 {
		slog.Info("bootstrap: reset stuck running tasks", "count", n)
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT assigned_agent_id, COALESCE(reviewer_id, user_id) FROM tasks
		 WHERE assigned_agent_id IS NOT NULL AND status = 'todo'`)
	if err != nil {
		slog.Warn("bootstrap queues", "err", err)
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, reviewerID string
		if err := rows.Scan(&id, &reviewerID); err == nil && id != "" {
			s.dispatch.Notify(id, reviewerID)
		}
	}
}

// notifyTodosForRuntime wakes the dispatcher for every agent with a `todo` task
// whose REVIEWER is this user — those tasks run on this user's runtime, so a
// freshly-online runtime of theirs unblocks them. Called when a daemon's
// `register` frame is ingested. Agents are no longer bound to a runtime, so any
// online runtime of the reviewer can serve any of the reviewer's pending todos.
func (s *Server) notifyTodosForRuntime(userID, runtimeID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT assigned_agent_id
		FROM tasks
		WHERE COALESCE(reviewer_id, user_id) = ?
		  AND status = 'todo'
		  AND assigned_agent_id IS NOT NULL`, userID)
	if err != nil {
		slog.Warn("runtime online: scan todos", "runtime", runtimeID, "err", err)
		return
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && id != "" {
			s.dispatch.Notify(id, userID)
		}
	}
}

// New constructs a Server.
func New(cfg *config.Config, conn *sql.DB) *Server {
	authSvc := auth.New(cfg, conn)
	// Seed the bootstrap admin account — a no-op unless a bootstrap
	// password is configured (see auth.EnsureAdmin).
	adminID, err := authSvc.EnsureAdmin(context.Background())
	if err != nil {
		slog.Error("seed admin account failed", "err", err)
	}
	// Auto-import is admin-only now (a single shared pipeline). Any watcher a
	// member created before this change would otherwise keep running in the
	// background while being invisible and unmanageable to everyone — and its
	// imported tasks would land under the creator's user_id, dodging the
	// per-user external-key dedup. Reassign every such watcher to the admin so
	// it stays manageable and all imports share the admin's user_id. reviewer_id
	// is left intact, so those imports keep routing to their original owner.
	// Done here (not in a numbered migration) because migrations run before the
	// admin account is seeded; idempotent, so it's safe on every boot.
	if adminID != "" {
		if _, err := conn.ExecContext(context.Background(),
			`UPDATE watchers SET user_id = ? WHERE user_id <> ?`, adminID, adminID); err != nil {
			slog.Error("reassign watchers to admin failed", "err", err)
		}
	}
	hub := daemonws.New(conn, authSvc, db.DialectFor(cfg.DBDriver))
	var box *secretbox.Box
	if cfg.EncryptionKey != "" {
		b, err := secretbox.New(cfg.EncryptionKey)
		if err != nil {
			// A set-but-invalid key is a config error worth failing loudly on,
			// but we don't want to take the whole server down — log and leave
			// box nil so token writes are rejected rather than mis-encrypted.
			slog.Error("invalid ENCRYPTION_KEY; per-user credential storage disabled", "err", err)
		} else {
			box = b
		}
	}
	s := &Server{
		cfg:      cfg,
		db:       conn,
		auth:     authSvc,
		pairing:  pairing.New(cfg, conn, authSvc),
		hub:      hub,
		dispatch: newDispatcher(conn, hub, db.DialectFor(cfg.DBDriver)),
		convOrch: newConvOrchestrator(),
		teamTok:  newTeamTokens(),
		dialect:  db.DialectFor(cfg.DBDriver),
		box:      box,
	}
	// A conversation turn finishing advances its batch: dispatch the next
	// queued turn, or release the conversation when the batch is done.
	hub.SetOnConversationTerminal(func(_, conversationID, turnID string) {
		s.advanceConversation(conversationID, turnID)
	})
	// Team MCP tool calls (delegate, list_teammates) arriving from a daemon.
	hub.SetOnTeamCall(s.handleTeamCall)
	// Terminal task events wake the per-agent dispatcher so the next
	// queued todo can run.
	hub.SetOnTaskTerminal(func(userID, agentID string) {
		s.dispatch.Notify(agentID, userID)
	})
	// Daemon coming online → re-poke dispatchers for any agents on
	// that runtime that had pre-existing todos. Fixes the startup
	// race where BootstrapQueues notifies before the daemon WS is
	// up, the dispatch hits ErrRuntimeOffline, rolls back, and the
	// todo sits stuck until some other event arrives.
	hub.SetOnRuntimeOnline(func(userID, runtimeID string) {
		s.notifyTodosForRuntime(userID, runtimeID)
	})
	hub.SetOnTaskReview(func(_, taskID, taskTitle string) {
		// One card to the global team channel, @mentioning the task's
		// reviewers. No-ops when no global webhook is configured.
		s.notifyTaskReview(taskID, taskTitle)
	})
	s.frontendDir = cfg.FrontendDir
	if s.frontendDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			s.frontendDir = filepath.Join(cwd, "..", "frontend", "dist")
		}
	}
	s.extensionDir = os.Getenv("EXTENSION_DIR")
	if s.extensionDir == "" {
		if cwd, err := os.Getwd(); err == nil {
			s.extensionDir = filepath.Join(cwd, "..", "extension")
		}
	}
	return s
}

// Routes returns the chi router with all routes mounted.
func (s *Server) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(chimw.RealIP)
	r.Use(chimw.Recoverer)
	r.Use(requestLogger)
	r.Use(cors.Handler(cors.Options{
		// CORS matches on origin (scheme://host) only — strip any path
		// (e.g. DashboardURL's /kanban prefix) so the header compares.
		AllowedOrigins:   []string{originOf(s.cfg.DashboardURL)},
		AllowedMethods:   []string{"GET", "POST", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Content-Type", "Authorization"},
		AllowCredentials: true,
	}))

	s.auth.Mount(r)
	s.pairing.MountPublic(r)

	r.Group(func(r chi.Router) {
		r.Use(s.auth.RequireAuth)
		r.Get("/api/me", s.handleMe)
		r.Get("/api/version", s.handleVersion)
		r.Post("/api/reset", s.handleReset)
		// Registered unconditionally (links appear in tasks and chat alike);
		// the handler degrades to {"available": false} without a native opener.
		r.Post("/api/native/open-url", s.handleOpenURL)
		s.pairing.MountAuthed(r)

		r.Get("/api/agents", s.handleListAgents)
		r.Post("/api/agents", s.handleCreateAgent)
		r.Patch("/api/agents/{id}", s.handleUpdateAgent)
		r.Patch("/api/agents/{id}/visibility", s.handleSetAgentVisibility)
		r.Delete("/api/agents/{id}", s.handleDeleteAgent)
		r.Get("/api/runtimes/{id}/list-dir", s.handleListRuntimeDir)
		r.Post("/api/runtimes/{id}/mkdir", s.handleRuntimeMkdir)
		r.Get("/api/runtimes/{id}/capabilities", s.handleDiscoverCapabilities)
		r.Get("/api/runtimes/{id}/marketplace/plugins", s.handleMarketplaceList)
		r.Post("/api/runtimes/{id}/marketplace/install", s.handleMarketplaceInstall)

		r.Get("/api/marketplace/sources", s.handleListMarketplaceSources)
		r.Post("/api/marketplace/sources", s.handleCreateMarketplaceSource)
		r.Delete("/api/marketplace/sources/{id}", s.handleDeleteMarketplaceSource)
		r.Post("/api/marketplace/sources/{id}/sync", s.handleSyncMarketplaceSource)
		r.Get("/api/marketplace/sources/{id}/plugins", s.handleListSourcePlugins)

		r.Get("/api/cc-switch/models", s.handleGetCCSwitchModels)

		r.Get("/api/settings", s.handleGetSettings)
		r.Patch("/api/settings", s.handleUpdateSettings)

		r.Get("/api/runtimes/{id}/connectors", s.handleRuntimeConnectorList)
		r.Put("/api/runtimes/{id}/connectors/{name}", s.handleRuntimeConnectorSet)
		r.Delete("/api/runtimes/{id}/connectors/{name}", s.handleRuntimeConnectorDelete)
		r.Post("/api/runtimes/{id}/env-probe", s.handleRuntimeEnvProbe)

		r.Get("/api/watchers", s.handleListWatchers)
		r.Get("/api/watchers/sources", s.handleListWatcherSources)
		r.Post("/api/watchers", s.handleCreateWatcher)
		r.Patch("/api/watchers/{id}", s.handleUpdateWatcher)
		r.Delete("/api/watchers/{id}", s.handleDeleteWatcher)
		r.Post("/api/watchers/{id}/run", s.handleRunWatcher)

		r.Get("/api/team/members", s.handleListTeamMembers)
		r.Get("/api/team/runtimes", s.handleListTeamRuntimes)

		r.Get("/api/tasks", s.handleListTasks)
		r.Post("/api/tasks", s.handleCreateTask)
		r.Get("/api/tasks/archived", s.handleListArchivedTasks)
		r.Post("/api/tasks/archive", s.handleArchiveTasksBatch)
		r.Post("/api/tasks/complete", s.handleCompleteTasksBatch)
		r.Post("/api/tasks/delete", s.handleDeleteTasksBatch)
		r.Get("/api/tasks/{id}", s.handleGetTask)
		r.Get("/api/tasks/{id}/messages", s.handleGetTaskMessages)
		r.Get("/api/tasks/{id}/resolve-file", s.handleResolveTaskFile)
		r.Get("/api/tasks/{id}/report.jsonl", s.handleViewReportJSONL)
		r.Post("/api/reports/preview", s.handleStoreReportPreview)
		r.Get("/api/reports/preview/{token}", s.handleGetReportPreview)
		r.Post("/api/tasks/{id}/start", s.handleStartTask)
		r.Post("/api/tasks/{id}/chat", s.handleChatTask)
		r.Post("/api/tasks/{id}/attachments", s.handleUploadTaskAttachments)
		r.Post("/api/tasks/{id}/cancel", s.handleCancelTask)
		r.Post("/api/tasks/{id}/retry", s.handleRetryTask)
		r.Post("/api/tasks/{id}/complete", s.handleCompleteTask)
		r.Post("/api/tasks/{id}/archive", s.handleArchiveTask)
		r.Delete("/api/tasks/{id}", s.handleDeleteTask)

		// Chat mode: always on in the single-user local build; team/prod
		// servers opt in via CHAT_ENABLED. When off, the routes aren't
		// registered at all. pick-directory is registered alongside — its
		// handler degrades to {"available": false} without a native picker.
		if s.chatEnabled() {
			r.Get("/api/conversations", s.handleListConversations)
			r.Post("/api/conversations", s.handleCreateConversation)
			r.Get("/api/conversations/{id}", s.handleGetConversation)
			r.Get("/api/conversations/{id}/reports", s.handleListConversationReports)
			r.Get("/api/conversations/{id}/report.jsonl", s.handleViewConversationReport)
			r.Post("/api/conversations/{id}/message", s.handleSendConversationMessage)
			r.Post("/api/conversations/{id}/attachments", s.handleUploadConversationAttachments)
			r.Post("/api/conversations/{id}/cancel", s.handleCancelConversation)
			r.Post("/api/conversations/{id}/archive", s.handleArchiveConversation)
			r.Delete("/api/conversations/{id}", s.handleDeleteConversation)
			r.Post("/api/native/pick-directory", s.handlePickDirectory)
		}
	})

	r.Get("/api/health", s.handleHealth)

	// Public task ingestion (NO AUTH): any upstream system can POST a task,
	// which auto-dispatches on the reviewer's runtime. Lives outside the
	// RequireAuth group on purpose. See handleIngestTask's security note.
	r.Post("/api/ingest/tasks", s.handleIngestTask)

	// Public daemon installer + binary downloads (no auth): the onboarding
	// dialog points users at `curl <server>/install.sh | bash`.
	r.Get("/install.sh", s.handleInstallScript)
	r.Get("/dl/daemon/{os}/{arch}", s.handleDaemonDownload)

	// Public browser-extension download (no auth): zips the embedded (or
	// on-disk) extension source with config.js rewritten to point at this
	// server, so the downloaded extension is ready to load with no config.
	r.Get("/extension.zip", s.handleExtensionZip)

	// WebSockets: /ws/daemon (Bearer token), /ws/dashboard (session cookie).
	// Don't put these under chi middleware that wraps the response writer
	// — websocket upgrade needs the raw http.ResponseWriter.
	r.Get("/ws/daemon", s.hub.HandleDaemon)
	r.Get("/ws/dashboard", s.hub.HandleDashboard)

	// SPA static files served via NotFound (NOT a "/*" route): a root-level
	// "/*" catch-all in chi shadows sibling single-segment routes like
	// /install.sh, whereas NotFound only fires when no explicit route matches.
	// So /api/*, /ws/*, /install.sh, /dl/* all win; everything else (assets,
	// client-routed paths) falls back to the SPA. Release builds embed the SPA
	// (-tags embed_ui); dev builds fall back to FRONTEND_DIR on disk.
	if ui, ok := webui.FS(); ok {
		r.NotFound(spaFallbackFS(ui).ServeHTTP)
	} else if s.frontendDir != "" {
		if _, err := os.Stat(s.frontendDir); err == nil {
			r.NotFound(spaFallbackFS(os.DirFS(s.frontendDir)).ServeHTTP)
		} else {
			slog.Warn("no SPA to serve: binary has no embedded UI and FRONTEND_DIR is missing — API works but there's no dashboard",
				"frontend_dir", s.frontendDir,
				"hint", "use a release build (SPA embedded) or set FRONTEND_DIR to a built frontend/dist")
		}
	} else {
		slog.Warn("no SPA to serve: binary has no embedded UI and FRONTEND_DIR is unset — API works but there's no dashboard",
			"hint", "use a release build (SPA embedded) or set FRONTEND_DIR to a built frontend/dist")
	}

	// Serve the whole app under a path prefix (e.g. /kanban) when configured.
	// StripPrefix removes it before chi routing, so every route above stays at
	// root and needs no change; a bare /kanban redirects to /kanban/.
	if base := s.cfg.BasePath; base != "" {
		mux := http.NewServeMux()
		mux.Handle(base+"/", http.StripPrefix(base, r))
		mux.HandleFunc(base, func(w http.ResponseWriter, req *http.Request) {
			http.Redirect(w, req, base+"/", http.StatusMovedPermanently)
		})
		// Health at root too, so kubelet probes (which hit the pod directly at
		// /api/health, with no base prefix) don't have to know the base path.
		mux.HandleFunc("/api/health", s.handleHealth)
		return mux
	}
	return r
}

// originOf returns the scheme://host of a URL, dropping path/query. Used for
// the CORS allow-list, which compares against the browser Origin header (no
// path). Falls back to the input if it doesn't parse.
func originOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return rawURL
	}
	return u.Scheme + "://" + u.Host
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ts": time.Now().UnixMilli()})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	// `local` marks the single-user desktop/local build (it sets
	// DEV_AUTH_BYPASS_EMAIL; the team/prod server never does). The SPA keys
	// desktop-only affordances off it; chat mode is gated on `chat_enabled`.
	writeJSON(w, http.StatusOK, struct {
		*auth.User
		Local       bool `json:"local"`
		ChatEnabled bool `json:"chat_enabled"`
		// NativeLinks: external links must be routed through
		// POST /api/native/open-url (Wails WebView drops target="_blank").
		NativeLinks bool `json:"native_links"`
	}{User: u, Local: s.isLocalMode(), ChatEnabled: s.chatEnabled(), NativeLinks: s.nativeOpenURL != nil})
}

// isLocalMode reports whether this server is the single-user desktop/local
// build. Desktop's applyLocalEnv sets DEV_AUTH_BYPASS_EMAIL; the team/prod
// server leaves it empty.
func (s *Server) isLocalMode() bool { return s.cfg.DevAuthBypassEmail != "" }

// chatEnabled reports whether chat mode (multi-agent conversations) is
// served: always in the local build, and on team servers that set
// CHAT_ENABLED. Conversation routes and the SPA entry point key off this.
func (s *Server) chatEnabled() bool { return s.isLocalMode() || s.cfg.ChatEnabled }

// handleVersion reports the server's build version for the portal's About
// dialog. "dev" for unstamped local builds.
func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	v := s.hub.ServerVersion()
	if v == "" {
		v = "dev"
	}
	writeJSON(w, http.StatusOK, map[string]string{"version": v})
}

// spaFallback serves files from the SPA build dir, falling back to index.html
// for unknown routes so the client-side router can take over.
//
// /api/* and /auth/* and /ws/* are never served as SPA HTML — a missing
// route there is a routing bug, and returning `<!doctype html>` to a fetch
// call that expects JSON produces the classic "Unexpected token '<', ..."
// SyntaxError on the client. Always return JSON 404 for those prefixes so
// the failure is loud and self-describing.
// spaFallbackFS serves the SPA from an fs.FS (embedded assets or os.DirFS
// of FRONTEND_DIR): real files are served as-is, unknown non-backend paths
// fall back to index.html so client-side routing works.
func spaFallbackFS(fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isBackendPath(r.URL.Path) {
			writeJSON(w, http.StatusNotFound, map[string]string{
				"error": "route_not_found",
				"path":  r.URL.Path,
				"hint":  "server binary may be out of date; rebuild and restart",
			})
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p != "" {
			if info, err := fs.Stat(fsys, p); err == nil && !info.IsDir() {
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		// Anything else → serve index.html, let the SPA route it.
		serveIndex(w, r, fsys)
	})
}

func serveIndex(w http.ResponseWriter, r *http.Request, fsys fs.FS) {
	b, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		http.Error(w, "ui not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", time.Time{}, strings.NewReader(string(b)))
}

func isBackendPath(p string) bool {
	return strings.HasPrefix(p, "/api/") ||
		strings.HasPrefix(p, "/auth/") ||
		strings.HasPrefix(p, "/ws/") ||
		strings.HasPrefix(p, "/dev/")
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("encode response", "err", err)
	}
}

func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		if strings.HasSuffix(r.URL.Path, "/health") {
			return
		}
		slog.Info(
			"http",
			"method", r.Method,
			"path", r.URL.Path,
			"status", ww.Status(),
			"dur", time.Since(start).Round(time.Millisecond),
		)
	})
}
