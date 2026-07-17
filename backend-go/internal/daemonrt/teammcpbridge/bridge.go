// Package teammcpbridge implements the daemon's `team-mcp` subcommand: a thin
// stdio↔streamable-HTTP proxy that lets Codex reach the daemon's loopback
// team-MCP endpoint.
//
// Codex only speaks MCP over stdio (a spawned subprocess), whereas the daemon
// serves the team tools over an authenticated loopback HTTP endpoint (see
// daemonrt/team_mcp.go). This bridge is spawned by codex as an MCP stdio
// server; it connects *upstream* to the HTTP endpoint as an MCP client, mirrors
// the upstream tool list downstream, and forwards every tools/call verbatim —
// including isError results, which the model must see so it can retry in-turn.
//
// The bridge is deliberately dumb: it adds no tools of its own and applies no
// policy. All authorization lives at the HTTP endpoint; the bearer token
// arrives via the OPEN_TICKETS_TEAM_MCP_TOKEN env var (never argv) and is
// attached to every upstream request.
package teammcpbridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EnvAddr and EnvToken are the env var names the managed codex config block
// sets when codex spawns this subcommand. They must match the names written
// by agentkind's managed-block renderer byte-for-byte.
const (
	EnvAddr  = "OPEN_TICKETS_TEAM_MCP_ADDR"
	EnvToken = "OPEN_TICKETS_TEAM_MCP_TOKEN"
)

// Run is the entry point for `daemon team-mcp`. It reads the loopback endpoint
// coordinates from the environment, wires an upstream streamable-HTTP client
// (bearer-authenticated) to a downstream stdio server, and proxies until the
// stdio peer (codex) disconnects or ctx is cancelled.
func Run(ctx context.Context) error {
	addr := strings.TrimSpace(os.Getenv(EnvAddr))
	token := strings.TrimSpace(os.Getenv(EnvToken))
	if addr == "" || token == "" {
		return fmt.Errorf("teammcpbridge: %s and %s must both be set", EnvAddr, EnvToken)
	}

	upstream := &mcp.StreamableClientTransport{
		Endpoint:   "http://" + addr + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token: token}},
	}
	return run(ctx, upstream, &mcp.StdioTransport{})
}

// run is the testable core: it connects to the upstream MCP server over the
// given transport, mirrors its tools onto a fresh downstream server, and serves
// that server over the downstream transport until the session ends or ctx is
// cancelled. Splitting transports out lets tests drive both ends over in-memory
// pipes without spawning a process or opening real sockets.
func run(ctx context.Context, upstream mcp.Transport, downstream mcp.Transport) error {
	client := mcp.NewClient(&mcp.Implementation{Name: "batonboard-team-bridge", Version: "0.1.0"}, nil)
	upSession, err := client.Connect(ctx, upstream, nil)
	if err != nil {
		return fmt.Errorf("teammcpbridge: connect upstream team endpoint: %w", err)
	}
	// Always tear the upstream session down so no keepalive/SSE goroutine leaks
	// past this function.
	defer func() { _ = upSession.Close() }()

	server := mcp.NewServer(&mcp.Implementation{Name: "batonboard_team", Version: "0.1.0"}, nil)
	if err := mirrorTools(ctx, upSession, server); err != nil {
		return err
	}

	// Serve the mirror over the downstream transport. Server.Run returns when
	// the stdio peer disconnects (codex exits) or ctx is cancelled.
	if err := server.Run(ctx, downstream); err != nil {
		// A cancelled context is a clean shutdown, not a failure.
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return fmt.Errorf("teammcpbridge: serve stdio: %w", err)
	}
	return nil
}

// mirrorTools lists the upstream tools and registers a forwarding handler for
// each on the downstream server. The upstream Tool value (name, description,
// input schema) is reused verbatim so the model sees an identical tool surface.
func mirrorTools(ctx context.Context, up *mcp.ClientSession, server *mcp.Server) error {
	lt, err := up.ListTools(ctx, nil)
	if err != nil {
		return fmt.Errorf("teammcpbridge: list upstream tools: %w", err)
	}
	for _, tool := range lt.Tools {
		// A tool with no input schema can't be re-registered via Server.AddTool
		// (it requires a type:"object" schema). Upstream tools always carry one;
		// default a permissive object schema just in case so we never drop a
		// tool.
		if tool.InputSchema == nil {
			tool.InputSchema = map[string]any{"type": "object"}
		}
		server.AddTool(tool, forwardHandler(up, tool.Name))
	}
	return nil
}

// forwardHandler returns a ToolHandler that forwards one downstream tools/call
// to the upstream session verbatim. Arguments arrive as a json.RawMessage
// (req.Params.Arguments) and are passed straight through; the upstream result —
// content, structured content, and the IsError flag — is returned unchanged so
// the calling model sees exactly what the team endpoint produced. A transport
// or protocol failure surfaces as the handler's error (a hard tool failure).
func forwardHandler(up *mcp.ClientSession, name string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		params := &mcp.CallToolParams{Name: name}
		if req != nil && req.Params != nil && len(req.Params.Arguments) > 0 {
			// Forward the raw arguments verbatim. json.RawMessage marshals back
			// to the identical bytes, so no re-encoding drift.
			params.Arguments = req.Params.Arguments
		}
		res, err := up.CallTool(ctx, params)
		if err != nil {
			return nil, fmt.Errorf("team tool %q failed: %w", name, err)
		}
		return res, nil
	}
}

// bearerTransport attaches the per-turn team token to every upstream request.
// The token lives only in this in-memory RoundTripper — never in argv — so it
// stays out of codex's process listing and any crash dumps.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}
