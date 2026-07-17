package daemonrt

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// teamToolTimeout bounds one team tool call end-to-end (daemon→server→back).
// Phase-1 tools are quick DB operations; the blocking `ask` tool (phase 3)
// will pass its own, much longer timeout.
const teamToolTimeout = 30 * time.Second

type ctxKeyTurnToken struct{}

type delegateArgs struct {
	Agent string `json:"agent" jsonschema:"the teammate's exact name (see list_teammates)"`
	Task  string `json:"task" jsonschema:"what the teammate should do, written to stand alone"`
}

type listTeammatesArgs struct{}

type fetchHistoryArgs struct {
	Before string `json:"before,omitempty" jsonschema:"pagination cursor from a previous fetch_history response; omit to start from the newest"`
	Author string `json:"author,omitempty" jsonschema:"only messages by this teammate name, or \"user\" for the user's messages"`
	Limit  int    `json:"limit,omitempty" jsonschema:"entries per page (default 5, max 10)"`
}

type fetchMessageArgs struct {
	ID string `json:"id" jsonschema:"the message id cited by a truncated entry"`
}

// startTeamMCP serves the team MCP server on a loopback port and returns its
// listen address ("127.0.0.1:<port>"). Every chat turn's --mcp-config points
// here; the per-turn bearer token arrives in the Authorization header and is
// forwarded with each tool call so the server knows which turn is calling.
func startTeamMCP(bridge *teamBridge) (string, error) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "team", Version: "0.1.0"}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name: "delegate",
		Description: "Hand a sub-task to another teammate agent. They are woken with your " +
			"task text and work independently in this shared workspace. " +
			"Use list_teammates to see who is available.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args delegateArgs) (*mcp.CallToolResult, any, error) {
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, nil, err
		}
		return toolResult(bridge.Call(ctx, protocol.ReqTeamCall{
			Token: tokenFrom(ctx), Tool: "delegate", Args: raw,
		}, teamToolTimeout))
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_teammates",
		Description: "List the teammate agents you can delegate to (name + what they're good at).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ listTeammatesArgs) (*mcp.CallToolResult, any, error) {
		return toolResult(bridge.Call(ctx, protocol.ReqTeamCall{
			Token: tokenFrom(ctx), Tool: "list_teammates",
		}, teamToolTimeout))
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "fetch_history",
		Description: "Fetch older messages from this conversation — the part your catch-up block " +
			"elided. Pages backwards from the newest; the response carries a cursor to continue " +
			"further back.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args fetchHistoryArgs) (*mcp.CallToolResult, any, error) {
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, nil, err
		}
		return toolResult(bridge.Call(ctx, protocol.ReqTeamCall{
			Token: tokenFrom(ctx), Tool: "fetch_history", Args: raw,
		}, teamToolTimeout))
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name: "fetch_message",
		Description: "Fetch the full, untruncated text of one conversation message by id — " +
			"use it when a truncated entry in your catch-up block or a fetch_history page " +
			"cites an id.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args fetchMessageArgs) (*mcp.CallToolResult, any, error) {
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, nil, err
		}
		return toolResult(bridge.Call(ctx, protocol.ReqTeamCall{
			Token: tokenFrom(ctx), Tool: "fetch_message", Args: raw,
		}, teamToolTimeout))
	})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	mux := http.NewServeMux()
	mux.Handle("/mcp", withBearer(handler))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	go func() { _ = http.Serve(ln, mux) }() //nolint:gosec // loopback only
	return ln.Addr().String(), nil
}

// withBearer copies the Authorization bearer into the request context so tool
// handlers can identify the calling turn.
func withBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKeyTurnToken{}, tok)))
	})
}

func tokenFrom(ctx context.Context) string {
	tok, _ := ctx.Value(ctxKeyTurnToken{}).(string)
	return tok
}

// toolResult maps a RespTeamCall onto MCP: Result → text; ToolError → isError
// text (the model sees it and can retry in-turn); Error → hard tool failure.
func toolResult(resp protocol.RespTeamCall) (*mcp.CallToolResult, any, error) {
	switch {
	case resp.Error != "":
		return nil, nil, errors.New(resp.Error)
	case resp.ToolError != "":
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: resp.ToolError}},
		}, nil, nil
	default:
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: resp.Result}},
		}, nil, nil
	}
}
