// Command daemon is the on-host batonboard agent runner.
//
// Phase 2 ships only the `login` subcommand: it pairs the daemon with a
// server account via the browser-callback flow and persists the resulting
// token to ~/.config/batonboard/credentials.json. WebSocket connection,
// agent execution, and task handling land in P3+.
package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/winterfx/batonboard/backend-go/internal/daemoncli"
	"github.com/winterfx/batonboard/backend-go/internal/daemonrt"
	"github.com/winterfx/batonboard/backend-go/internal/daemonrt/teammcpbridge"
)

//go:embed VERSION
var daemonVersionRaw string

// daemonVersion is the daemon's build version, baked in from cmd/daemon/VERSION
// via go:embed. It is bumped by hand (see scripts/bump-daemon.sh + the CI
// guard) whenever the daemon changes — independent of the server version and
// of git, so it works even where git is unavailable at build time. The server
// reads the same version from the release manifest it serves and flags any
// connected daemon reporting a different one.
var daemonVersion = strings.TrimSpace(daemonVersionRaw)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "login":
		err = runLogin(args)
	case "run":
		err = runRun(args)
	case "status":
		err = runStatus(args)
	case "logout":
		err = runLogout(args)
	case "team-mcp":
		err = runTeamMCP(args)
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", cmd, err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  daemon run [--server <url>]     Connect to server (auto-pairs on first run;
                                  --server defaults to http://localhost:8787)
  daemon login [--server <url>]   Explicitly (re)pair this machine
  daemon status                   Print current credentials (if any)
  daemon logout                   Forget local credentials
  daemon team-mcp                 Team-MCP stdio bridge (spawned by codex; reads
                                  OPEN_TICKETS_TEAM_MCP_ADDR/TOKEN from the env)
`)
}

const defaultServerURL = "http://localhost:8787"

func runLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	server := fs.String("server", defaultServerURL, "Server URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return daemoncli.Login(*server)
}

func runRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	// Only used on the first run (to pair); afterwards the server URL comes
	// from the saved credentials. Defaults to a local server — pass --server
	// for a remote one.
	server := fs.String("server", defaultServerURL, "Server URL (used on first run to pair)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	creds, err := daemoncli.Load()
	if err != nil {
		return err
	}
	if creds == nil {
		slog.Info("no credentials found, starting login flow", "server", *server)
		if err := daemoncli.Login(*server); err != nil {
			return fmt.Errorf("login: %w", err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		s := <-sig
		slog.Info("signal", "sig", s.String())
		cancel()
	}()
	return daemonrt.RunWithCreds(ctx, daemonVersion)
}

// runTeamMCP runs the `team-mcp` stdio bridge. Codex spawns this as an MCP
// stdio server (see agentkind's managed CODEX_HOME block); stdout is the MCP
// channel, so all diagnostics must go to stderr (slog is already wired there).
// It exits when the codex peer disconnects (stdin closes) or on SIGINT/SIGTERM.
func runTeamMCP(args []string) error {
	fs := flag.NewFlagSet("team-mcp", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sig
		cancel()
	}()
	return teammcpbridge.Run(ctx)
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	return daemoncli.Status()
}

func runLogout(args []string) error {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	return daemoncli.Logout()
}
