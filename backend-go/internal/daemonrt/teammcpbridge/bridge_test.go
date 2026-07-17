package teammcpbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// echoArgs is the delegate tool's input in the fake upstream server. It mirrors
// the real team server's delegate shape closely enough to prove verbatim
// argument forwarding.
type echoArgs struct {
	Agent string `json:"agent"`
	Task  string `json:"task"`
}

// newUpstream builds an in-process streamable-HTTP MCP server exposing a
// "delegate" tool that echoes its args, plus a "boom" tool that always returns
// an isError result. A bearer middleware rejects any token != wantToken with
// 401 so the bridge's auth-failure path can be exercised.
func newUpstream(t *testing.T, wantToken string) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "team", Version: "0.1.0"}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "delegate",
		Description: "echo back the args",
	}, func(_ context.Context, _ *mcp.CallToolRequest, args echoArgs) (*mcp.CallToolResult, any, error) {
		raw, _ := json.Marshal(args)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + string(raw)}},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "boom",
		Description: "always fails at the tool level",
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: "kaboom"}},
		}, nil, nil
	})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if tok != wantToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// runBridgeInBackground starts the bridge core against the given upstream over
// an in-memory downstream transport and returns a connected client session for
// the downstream side plus a channel carrying the bridge's exit error.
func runBridgeInBackground(t *testing.T, ctx context.Context, endpoint, token string) (*mcp.ClientSession, <-chan error) {
	t.Helper()
	serverT, clientT := mcp.NewInMemoryTransports()

	upstream := &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: bearerRT{token: token}},
	}

	errCh := make(chan error, 1)
	go func() { errCh <- run(ctx, upstream, serverT) }()

	// The server side must be connected before the client initializes; run()
	// connects it, but we race the goroutine, so retry Connect briefly.
	client := mcp.NewClient(&mcp.Implementation{Name: "codex", Version: "0"}, nil)
	var (
		session *mcp.ClientSession
		err     error
	)
	deadline := time.Now().Add(3 * time.Second)
	for {
		session, err = client.Connect(ctx, clientT, nil)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("connect downstream: %v", err)
		}
		select {
		case be := <-errCh:
			t.Fatalf("bridge exited before client connected: %v", be)
		case <-time.After(20 * time.Millisecond):
		}
	}
	return session, errCh
}

// bearerRT injects the Authorization header, exactly like the codex-written
// managed block would arrange for the real bridge.
type bearerRT struct{ token string }

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestBridgeMirrorsToolsAndForwardsCalls(t *testing.T) {
	const token = "tok-xyz"
	up := newUpstream(t, token)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	session, errCh := runBridgeInBackground(t, ctx, up.URL+"/mcp", token)
	defer func() { _ = session.Close() }()

	// tools/list must mirror the upstream tools.
	lt, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range lt.Tools {
		names[tool.Name] = true
	}
	if !names["delegate"] || !names["boom"] {
		t.Fatalf("mirrored tools missing; got %v", names)
	}

	// tools/call round-trips the result verbatim.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "delegate",
		Arguments: map[string]any{"agent": "reviewer", "task": "check auth.go"},
	})
	if err != nil {
		t.Fatalf("CallTool delegate: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected isError on delegate: %+v", res.Content)
	}
	txt := textOf(t, res)
	if !strings.Contains(txt, `"agent":"reviewer"`) || !strings.Contains(txt, `"task":"check auth.go"`) {
		t.Errorf("delegate args not forwarded verbatim; got %q", txt)
	}

	// isError results pass through faithfully (the model must see them).
	boom, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "boom"})
	if err != nil {
		t.Fatalf("CallTool boom returned a hard error, want an isError result: %v", err)
	}
	if !boom.IsError {
		t.Errorf("boom result IsError = false, want true")
	}
	if !strings.Contains(textOf(t, boom), "kaboom") {
		t.Errorf("boom content = %q, want to contain kaboom", textOf(t, boom))
	}

	// The bridge must still be serving (it only exits on peer disconnect / ctx).
	select {
	case err := <-errCh:
		t.Fatalf("bridge exited mid-session: %v", err)
	default:
	}

	// Closing the downstream client session should let the bridge's Server.Run
	// return cleanly (no leak, no error).
	_ = session.Close()
	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("bridge exit after clean disconnect = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Error("bridge did not exit after the downstream session closed (possible goroutine leak)")
	}
}

func TestBridgeWrongTokenFailsToConnect(t *testing.T) {
	up := newUpstream(t, "correct-token")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	serverT, _ := mcp.NewInMemoryTransports()
	upstream := &mcp.StreamableClientTransport{
		Endpoint:   up.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerRT{token: "WRONG"}},
	}

	err := run(ctx, upstream, serverT)
	if err == nil {
		t.Fatal("bridge run with a wrong token should fail (upstream 401), got nil")
	}
	// The failure must clearly relate to the upstream connection, not be a
	// silent success.
	if !strings.Contains(strings.ToLower(err.Error()), "upstream") &&
		!strings.Contains(err.Error(), "401") &&
		!strings.Contains(strings.ToLower(err.Error()), "unauthor") {
		t.Errorf("wrong-token error = %v, want it to mention the upstream/auth failure", err)
	}
}

func TestRunMissingEnvErrors(t *testing.T) {
	t.Setenv("OPEN_TICKETS_TEAM_MCP_ADDR", "")
	t.Setenv("OPEN_TICKETS_TEAM_MCP_TOKEN", "")
	if err := Run(context.Background()); err == nil {
		t.Fatal("Run with no env should error, got nil")
	}
}

func textOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	var sb strings.Builder
	for _, c := range res.Content {
		tc, ok := c.(*mcp.TextContent)
		if !ok {
			t.Fatalf("non-text content in result: %T", c)
		}
		sb.WriteString(tc.Text)
	}
	return sb.String()
}
