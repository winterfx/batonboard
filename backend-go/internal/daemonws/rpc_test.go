package daemonws

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// TestRPCRoundTrip wires a fake daemon that echoes back resp:list_dir
// frames keyed by the incoming request_id and verifies Hub.RPC plumbs
// the call cleanly.
func TestRPCRoundTrip(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dc := h.dialDaemon(ctx)
	defer dc.Close(websocket.StatusNormalClosure, "")

	// Daemon side: read req:list_dir, reply with a canned payload.
	go func() {
		for {
			_, data, err := dc.Read(ctx)
			if err != nil {
				return
			}
			f, err := protocol.Decode(data)
			if err != nil || f.Type != protocol.TypeReqListDir {
				continue
			}
			reply, _ := protocol.EncodeReply(protocol.TypeRespListDir, f.RequestID, protocol.RespListDir{
				Path: "/Users/test",
				Entries: []protocol.DirEntry{
					{Name: "Developer", IsDir: true},
					{Name: "readme.md", IsDir: false},
				},
			})
			wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_ = dc.Write(wctx, websocket.MessageText, reply)
			cancel()
		}
	}()

	// Daemon must register before the hub knows about it.
	writeFrame(t, dc, protocol.TypeRegister, protocol.Register{RuntimeID: h.runtime})
	// Give the hub a moment to process register.
	time.Sleep(200 * time.Millisecond)

	var resp protocol.RespListDir
	if err := h.hub.RPC(ctx, h.runtime, protocol.TypeReqListDir,
		protocol.ReqListDir{Path: "/Users/test"}, &resp); err != nil {
		t.Fatalf("RPC: %v", err)
	}
	if resp.Path != "/Users/test" || len(resp.Entries) != 2 {
		t.Fatalf("bad resp: %+v", resp)
	}
	if resp.Entries[0].Name != "Developer" || !resp.Entries[0].IsDir {
		t.Fatalf("bad first entry: %+v", resp.Entries[0])
	}
}

func TestRPCOfflineRuntime(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := h.hub.RPC(ctx, "no-such-runtime", protocol.TypeReqListDir, protocol.ReqListDir{}, nil)
	if !errors.Is(err, ErrRuntimeOffline) {
		t.Fatalf("expected ErrRuntimeOffline, got %v", err)
	}
}

func TestRPCTimeout(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	dc := h.dialDaemon(ctx)
	defer dc.Close(websocket.StatusNormalClosure, "")
	writeFrame(t, dc, protocol.TypeRegister, protocol.Register{RuntimeID: h.runtime})
	// Drain reads so coder/websocket doesn't backpressure, but never reply.
	go func() {
		for {
			if _, _, err := dc.Read(ctx); err != nil {
				return
			}
		}
	}()
	time.Sleep(200 * time.Millisecond)

	// Lower timeout for the test — patch via test helper.
	prev := h.hub
	_ = prev
	// We rely on the public 5s timeout — that's reasonable in CI. Skip
	// the slow leg if we'd otherwise have to wait too long for vet/test.
	if testing.Short() {
		t.Skip("skipping 5s timeout test in -short mode")
	}
	err := h.hub.RPC(ctx, h.runtime, protocol.TypeReqListDir, protocol.ReqListDir{}, nil)
	if !errors.Is(err, ErrRPCTimeout) {
		t.Fatalf("expected ErrRPCTimeout, got %v", err)
	}
}

// keep an unused import check happy when net/http types creep in
var _ = http.StatusOK
