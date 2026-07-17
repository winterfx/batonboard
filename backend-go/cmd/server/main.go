// Command server runs the batonboard HTTP server.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/internal/secretbox"
	"github.com/winterfx/batonboard/backend-go/internal/server"
	"github.com/winterfx/batonboard/backend-go/internal/watcher"
)

// version is stamped at release time via -ldflags "-X main.version=...".
var version = "dev"

// notifierFunc adapts a plain func to watcher.Notifier without
// pulling the runner into the server package.
type notifierFunc func(string, string)

func (f notifierFunc) Notify(id, userID string) { f(id, userID) }

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))
	slog.Info("batonboard server", "version", version)

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}

	conn, err := db.Open(cfg)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer func() { _ = conn.Close() }()

	srv := server.New(cfg, conn)
	srv.Hub().SetVersions(version, cfg.LatestDaemonVersion, cfg.ServerURL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Hub().Run(ctx)
	srv.BootstrapQueues(ctx)

	wr := watcher.NewRunner(conn, watcher.Options{
		Notifier:    notifierFunc(srv.NotifyAgent),
		Broadcaster: srv.Hub(),
		LoadCreds:   makeCredsLoader(cfg, conn, srv.Box()),
		Dialect:     db.DialectFor(cfg.DBDriver),
	})
	go wr.Run(ctx)

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		slog.Info("listening", "addr", addr, "server_url", cfg.ServerURL, "dashboard_url", cfg.DashboardURL)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "err", err)
			cancel()
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-ctx.Done():
	case s := <-sig:
		slog.Info("signal", "sig", s.String())
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		slog.Warn("http shutdown", "err", err)
	}
	return nil
}

// makeCredsLoader returns a loader keyed by (userID, source). Credentials are
// now team-wide: it looks up the shared service-account creds in app_settings
// first (tokens decrypted via box), and falls back to the global
// ATLASSIAN_*/GITHUB_TOKEN env creds when none are configured. The userID is
// unused — there are no per-user credentials any more.
//
// box is nil when ENCRYPTION_KEY is unset; in that case stored tokens can't be
// decrypted, so the loader always falls back to env.
func makeCredsLoader(cfg *config.Config, conn *sql.DB, box *secretbox.Box) watcher.CredsLoader {
	envJira := func() watcher.Credentials {
		return watcher.Credentials{
			"base_url":  cfg.JiraBaseURL,
			"email":     cfg.JiraEmail,
			"api_token": cfg.JiraAPIToken,
		}
	}
	envGitHub := func() watcher.Credentials {
		return watcher.Credentials{"token": os.Getenv("GITHUB_TOKEN")}
	}

	return func(_, source string) watcher.Credentials {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		appSetting := func(key string) string {
			var v string
			_ = conn.QueryRowContext(ctx,
				`SELECT setting_value FROM app_settings WHERE setting_key = ?`, key).Scan(&v)
			return v
		}
		decrypt := func(enc string) string {
			if enc == "" || box == nil {
				return ""
			}
			pt, derr := box.Decrypt(enc)
			if derr != nil {
				slog.Warn("creds: token decrypt failed, falling back to env", "source", source, "err", derr)
				return ""
			}
			return pt
		}

		switch source {
		case "jira":
			// Site is fixed (cfg.JiraBaseURL). Use the stored shared creds only
			// when both email and token are present; otherwise fall back to env.
			email := appSetting("jira_email")
			token := decrypt(appSetting("jira_api_token_enc"))
			if email != "" && token != "" {
				return watcher.Credentials{"base_url": cfg.JiraBaseURL, "email": email, "api_token": token}
			}
			return envJira()
		case "github":
			if token := decrypt(appSetting("github_token_enc")); token != "" {
				return watcher.Credentials{"token": token}
			}
			return envGitHub()
		}
		return nil
	}
}
