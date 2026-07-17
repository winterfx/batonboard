package daemonrt

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// authRT injects the per-turn bearer like claude's --mcp-config headers do.
type authRT struct{ token string }

func (a authRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+a.token)
	return http.DefaultTransport.RoundTrip(r)
}

func TestTeamMCPEndToEnd(t *testing.T) {
	bridge := newTeamBridge()
	// 假 sender：把请求原样回环成一个成功响应，并把收到的 token/tool 记下来。
	gotReq := make(chan protocol.ReqTeamCall, 1)
	bridge.SetSender(func(_ context.Context, data []byte) error {
		f, err := protocol.Decode(data)
		if err != nil {
			return err
		}
		var req protocol.ReqTeamCall
		if err := f.DecodePayload(&req); err != nil {
			return err
		}
		gotReq <- req
		reply, _ := protocol.EncodeReply(protocol.TypeRespTeamCall, f.RequestID,
			protocol.RespTeamCall{Result: "queued for @reviewer"})
		rf, _ := protocol.Decode(reply)
		go bridge.Deliver(rf)
		return nil
	})

	addr, err := startTeamMCP(bridge)
	if err != nil {
		t.Fatalf("startTeamMCP: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   "http://" + addr + "/mcp",
		HTTPClient: &http.Client{Transport: authRT{token: "tok-123"}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = session.Close() }()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "delegate",
		Arguments: map[string]any{"agent": "reviewer", "task": "check auth.go"},
	})
	if err != nil {
		t.Fatalf("call delegate: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}
	req := <-gotReq
	if req.Token != "tok-123" || req.Tool != "delegate" {
		t.Fatalf("bridge saw %+v", req)
	}
}
