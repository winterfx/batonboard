package main

import (
	"context"
	"flag"

	"github.com/winterfx/batonboard/backend-go/internal/daemonrt/teammcpbridge"
)

// runHeadlessSubcommand handles helper modes that may be spawned through this
// executable. In the packaged desktop build os.Executable points at the app's
// own binary, so Codex starts the Team-MCP bridge by invoking it with
// "team-mcp". That path must return before Wails is initialized or every
// mentioned Codex agent opens another desktop window.
func runHeadlessSubcommand(ctx context.Context, args []string) (bool, error) {
	if len(args) == 0 || args[0] != "team-mcp" {
		return false, nil
	}

	flags := flag.NewFlagSet("team-mcp", flag.ContinueOnError)
	if err := flags.Parse(args[1:]); err != nil {
		return true, err
	}
	return true, teammcpbridge.Run(ctx)
}
