package daemonrt

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

func TestTeamBridgeCallDeliver(t *testing.T) {
	b := newTeamBridge()
	sent := make(chan protocol.Frame, 1)
	b.SetSender(func(_ context.Context, data []byte) error {
		f, err := protocol.Decode(data)
		if err != nil {
			t.Errorf("sent frame decode: %v", err)
		}
		sent <- f
		return nil
	})

	done := make(chan protocol.RespTeamCall, 1)
	go func() {
		done <- b.Call(context.Background(), protocol.ReqTeamCall{
			Token: "tok", Tool: "delegate", Args: json.RawMessage(`{"agent":"a","task":"t"}`),
		}, 5*time.Second)
	}()

	f := <-sent
	if f.Type != protocol.TypeReqTeamCall || f.RequestID == "" {
		t.Fatalf("bad outbound frame: %+v", f)
	}
	reply, _ := protocol.EncodeReply(protocol.TypeRespTeamCall, f.RequestID, protocol.RespTeamCall{Result: "queued"})
	rf, _ := protocol.Decode(reply)
	if !b.Deliver(rf) {
		t.Fatal("Deliver found no waiter")
	}
	if resp := <-done; resp.Result != "queued" {
		t.Fatalf("resp mismatch: %+v", resp)
	}
	if b.Deliver(rf) {
		t.Fatal("duplicate Deliver should be a no-op")
	}
}

func TestTeamBridgeDisconnected(t *testing.T) {
	b := newTeamBridge()
	if resp := b.Call(context.Background(), protocol.ReqTeamCall{Tool: "delegate"}, time.Second); resp.Error == "" {
		t.Fatalf("want disconnected error, got %+v", resp)
	}
}

func TestTeamBridgeTimeout(t *testing.T) {
	b := newTeamBridge()
	b.SetSender(func(context.Context, []byte) error { return nil }) // 黑洞
	if resp := b.Call(context.Background(), protocol.ReqTeamCall{Tool: "delegate"}, 50*time.Millisecond); resp.Error == "" {
		t.Fatalf("want timeout error, got %+v", resp)
	}
}

func TestTeamBridgeFailAll(t *testing.T) {
	b := newTeamBridge()
	b.SetSender(func(context.Context, []byte) error { return nil })
	done := make(chan protocol.RespTeamCall, 1)
	go func() { done <- b.Call(context.Background(), protocol.ReqTeamCall{Tool: "delegate"}, 5*time.Second) }()
	time.Sleep(20 * time.Millisecond) // 让 Call 完成注册
	b.FailAll("server connection lost")
	if resp := <-done; resp.Error == "" {
		t.Fatalf("want fail-all error, got %+v", resp)
	}
}
