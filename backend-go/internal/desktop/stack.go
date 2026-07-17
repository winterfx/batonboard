// Package desktop assembles the batonboard backend as an in-process,
// single-user local stack for the macOS desktop build (Wails).
//
// It is the desktop counterpart to cmd/server/main.go: same Server, Hub,
// watcher Runner and DB, but bound to a loopback ephemeral port, driven
// from SQLite under the macOS Application Support directory, and with
// /dev/login auto-provisioning a local user so there is no login wall.
//
// This package has NO dependency on Wails so that `go build ./...` and
// `go test ./...` stay green without the GUI toolchain. The Wails entry
// point (cmd/desktop, behind the `wails` build tag) consumes Stack.
package desktop

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/daemonrt"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/internal/pairing"
	"github.com/winterfx/batonboard/backend-go/internal/server"
	"github.com/winterfx/batonboard/backend-go/internal/watcher"
)

// localBypassEmail is the synthetic identity the desktop app signs in as.
// It only matters that it is stable across launches so the same user row
// (and its tasks/settings) is reused.
const localBypassEmail = "local@batonboard.app"

// notifierFunc adapts a plain func to watcher.Notifier (mirrors the
// adapter in cmd/server/main.go).
type notifierFunc func(string, string)

func (f notifierFunc) Notify(id, userID string) { f(id, userID) }

// Stack is a running in-process backend. Construct it with Start and tear
// it down with Stop. URL is the loopback address the WebView should load.
type Stack struct {
	URL      string // e.g. http://127.0.0.1:53124
	LoginURL string // URL that auto-signs-in the local user, then redirects to the SPA

	srv     *server.Server
	httpSrv *http.Server
	conn    *sql.DB
	cancel  context.CancelFunc
}

// SetNativeDirPicker wires an OS-native folder picker into the backend so chat
// mode's "Browse…" can open it. The Wails build passes a closure backed by
// application.Dialog; headless runs leave it unset.
func (s *Stack) SetNativeDirPicker(fn func(ctx context.Context) (string, error)) {
	if s.srv != nil {
		s.srv.SetNativeDirPicker(fn)
	}
}

// SetNativeOpenFile wires an OS file opener so report HTML is opened in the
// system browser rather than inside WKWebView. The Wails build passes a
// closure backed by exec.Command("open", path); headless runs leave it unset.
func (s *Stack) SetNativeOpenFile(fn func(path string) error) {
	if s.srv != nil {
		s.srv.SetNativeOpenFile(fn)
	}
}

// SetNativeOpenURL wires an OS URL opener so external links (target="_blank",
// vscode:// deep links) open outside WKWebView, which drops them silently.
// The Wails build passes a closure backed by exec.Command("open", url);
// headless runs leave it unset.
func (s *Stack) SetNativeOpenURL(fn func(url string) error) {
	if s.srv != nil {
		s.srv.SetNativeOpenURL(fn)
	}
}

// Start brings up the full local backend on a loopback ephemeral port:
// DB → Server (+ Hub) → watcher Runner → HTTP server. It returns once the
// listener is bound and serving in the background.
//
// The caller owns the returned Stack and must call Stop to shut it down.
func Start(parent context.Context) (*Stack, error) {
	// Grab a free loopback port up front and keep the listener — serving on
	// it directly avoids the bind-after-close race a "pick a port" helper
	// would have, and lets us stamp SERVER_URL/DASHBOARD_URL before config
	// load so notify links and redirects point at the right origin.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("desktop: bind loopback: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)

	if err := applyLocalEnv(baseURL, port); err != nil {
		_ = ln.Close()
		return nil, err
	}

	cfg, err := config.Load()
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("desktop: config: %w", err)
	}

	conn, err := db.Open(cfg)
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("desktop: open db: %w", err)
	}

	srv := server.New(cfg, conn)

	ctx, cancel := context.WithCancel(parent)

	go srv.Hub().Run(ctx)
	srv.BootstrapQueues(ctx)

	wr := watcher.NewRunner(conn, watcher.Options{
		Notifier:    notifierFunc(srv.NotifyAgent),
		Broadcaster: srv.Hub(),
		LoadCreds:   envCredsLoader(cfg),
		Dialect:     db.DialectFor(cfg.DBDriver),
	})
	go wr.Run(ctx)

	httpSrv := &http.Server{
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		slog.Info("desktop: serving", "url", baseURL)
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("desktop: http server error", "err", err)
			cancel()
		}
	}()

	// Run agents locally: provision the single local user + a runtime, mint a
	// daemon token, and dial our own loopback /ws/daemon. Best-effort — if it
	// fails the board/UI still works, agents just can't execute.
	startLocalDaemon(ctx, cfg, conn, baseURL)

	return &Stack{
		URL:      baseURL,
		LoginURL: baseURL + "/dev/login?next=/",
		srv:      srv,
		httpSrv:  httpSrv,
		conn:     conn,
		cancel:   cancel,
	}, nil
}

// Stop gracefully shuts the stack down: stops background workers, drains
// in-flight HTTP, and closes the DB. Safe to call once.
func (s *Stack) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.httpSrv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.httpSrv.Shutdown(shutdownCtx); err != nil {
			slog.Warn("desktop: http shutdown", "err", err)
		}
	}
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

// startLocalDaemon provisions the local user + runtime, mints a daemon token,
// and starts the in-process agent runner dialing our own loopback server. The
// runner (daemonrt.Run) loops with reconnect backoff until ctx is cancelled,
// so it tolerates racing ahead of the HTTP listener being ready.
//
// Everything here is best-effort: a failure is logged and the app continues
// without local agent execution rather than refusing to launch.
func startLocalDaemon(ctx context.Context, cfg *config.Config, conn *sql.DB, baseURL string) {
	// Provision the same identity /dev/login uses, so the WebView's later
	// sign-in reuses this row instead of forking a second user.
	authSvc := auth.New(cfg, conn)
	u, err := authSvc.EnsureUser(ctx,
		"dev:"+localBypassEmail, localBypassEmail, "dev ("+localBypassEmail+")")
	if err != nil {
		slog.Warn("desktop: provision local user failed; agents disabled", "err", err)
		return
	}

	hostname, _ := os.Hostname()
	token, runtimeID, err := pairing.EnsureLocalRuntime(ctx, conn, u.ID, hostname, "This Mac")
	if err != nil {
		slog.Warn("desktop: mint local daemon token failed; agents disabled", "err", err)
		return
	}

	go func() {
		if err := daemonrt.Run(ctx, daemonrt.Config{
			Server:    baseURL,
			Token:     token,
			RuntimeID: runtimeID,
			DaemonVer: "desktop",
		}); err != nil {
			slog.Warn("desktop: agent runner exited", "err", err)
		}
	}()
	slog.Info("desktop: local agent runner started", "runtime", runtimeID)
}

// applyLocalEnv sets the environment that config.Load reads, choosing
// macOS-appropriate defaults for a single-user local app. It only fills
// values the user hasn't already overridden, so power users can still set
// e.g. DATA_DIR or ENCRYPTION_KEY explicitly.
func applyLocalEnv(baseURL string, port int) error {
	augmentPath()
	setDefault("HOST", "127.0.0.1")
	setDefault("PORT", fmt.Sprintf("%d", port))
	setDefault("DB_DRIVER", "sqlite")
	setDefault("SERVER_URL", baseURL)
	setDefault("DASHBOARD_URL", baseURL)
	// Single-user desktop: no login wall. /dev/login upserts this identity
	// and sets the session cookie. Never set in the server/web build.
	setDefault("DEV_AUTH_BYPASS_EMAIL", localBypassEmail)
	// There is no separate admin in a single-user app: the local user IS the
	// admin, so it can edit settings/watchers. (Server build defaults
	// ADMIN_EMAIL to the hardcoded bootstrap admin instead.)
	setDefault("ADMIN_EMAIL", localBypassEmail)
	// Let the single-user app browse + pick any real project under $HOME (chat
	// mode's workspace picker), instead of being confined to the daemon's
	// throwaway sandbox roots. It's the user's own machine.
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		setDefault("BATONBOARD_BROWSE_ROOTS", home)
	}

	if os.Getenv("DATA_DIR") == "" {
		dir, err := appSupportDir()
		if err != nil {
			return fmt.Errorf("desktop: locate data dir: %w", err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("desktop: create data dir %q: %w", dir, err)
		}
		_ = os.Setenv("DATA_DIR", dir)
	}
	return nil
}

func setDefault(key, val string) {
	if os.Getenv(key) == "" {
		_ = os.Setenv(key, val)
	}
}

// augmentPath appends the standard user-level bin dirs to PATH when absent.
// A GUI app launched via Finder inherits launchd's minimal PATH
// (/usr/bin:/bin:/usr/sbin:/sbin), which misses Homebrew and npm/pipx-style
// install locations — the in-process daemon would then find no agent CLIs
// and the local runtime would advertise zero harness capabilities. Appending
// (not prepending) keeps any explicit user PATH taking precedence. We
// deliberately avoid resolving the login-shell PATH (`zsh -lc`): shell init
// can hang or print, and these three dirs cover the standard installs.
func augmentPath() {
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	sep := string(os.PathListSeparator)
	parts := strings.Split(os.Getenv("PATH"), sep)
	have := make(map[string]bool, len(parts))
	for _, p := range parts {
		have[p] = true
	}
	for _, d := range dirs {
		if !have[d] {
			parts = append(parts, d)
		}
	}
	_ = os.Setenv("PATH", strings.Join(parts, sep))
}

// appSupportDir returns ~/Library/Application Support/batonboard on macOS
// (and the platform equivalent elsewhere, for dev on Linux).
func appSupportDir() (string, error) {
	base, err := os.UserConfigDir() // macOS: ~/Library/Application Support
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "batonboard", "data"), nil
}

// envCredsLoader is a minimal watcher creds loader for the local build: it
// returns the global ATLASSIAN_*/GITHUB_TOKEN env credentials and ignores
// per-user storage. The server build's loader (cmd/server/main.go) also
// consults user_settings; the desktop single-user app can adopt that later
// if per-watcher creds via the UI are wanted.
func envCredsLoader(cfg *config.Config) watcher.CredsLoader {
	return func(_userID, source string) watcher.Credentials {
		switch source {
		case "jira":
			return watcher.Credentials{
				"base_url":  cfg.JiraBaseURL,
				"email":     cfg.JiraEmail,
				"api_token": cfg.JiraAPIToken,
			}
		case "github":
			return watcher.Credentials{"token": os.Getenv("GITHUB_TOKEN")}
		}
		return nil
	}
}
