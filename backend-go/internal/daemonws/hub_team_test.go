package daemonws

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

func TestHandleTeamCallFrame(t *testing.T) {
	h := &Hub{}
	h.SetOnTeamCall(func(userID string, req protocol.ReqTeamCall) protocol.RespTeamCall {
		if userID != "u1" || req.Tool != "delegate" || req.Token != "tok" {
			t.Errorf("callback got %q %+v", userID, req)
		}
		return protocol.RespTeamCall{Result: "queued"}
	})

	raw, err := protocol.EncodeReply(protocol.TypeReqTeamCall, "rq-7", protocol.ReqTeamCall{
		Token: "tok", Tool: "delegate", Args: json.RawMessage(`{"agent":"a","task":"t"}`),
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	f, err := protocol.Decode(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	got := make(chan []byte, 1)
	h.handleTeamCallFrame("u1", f, func(msg []byte) { got <- msg })

	select {
	case msg := <-got:
		rf, err := protocol.Decode(msg)
		if err != nil {
			t.Fatalf("reply decode: %v", err)
		}
		if rf.Type != protocol.TypeRespTeamCall || rf.RequestID != "rq-7" {
			t.Fatalf("reply frame mismatch: %+v", rf)
		}
		var resp protocol.RespTeamCall
		if err := rf.DecodePayload(&resp); err != nil {
			t.Fatalf("reply payload: %v", err)
		}
		if resp.Result != "queued" {
			t.Fatalf("resp mismatch: %+v", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no reply within 2s")
	}
}

func TestHandleTeamCallFrameNoCallback(t *testing.T) {
	h := &Hub{}
	raw, _ := protocol.EncodeReply(protocol.TypeReqTeamCall, "rq-8", protocol.ReqTeamCall{Token: "x", Tool: "delegate"})
	f, _ := protocol.Decode(raw)
	got := make(chan []byte, 1)
	h.handleTeamCallFrame("u1", f, func(msg []byte) { got <- msg })
	select {
	case msg := <-got:
		rf, _ := protocol.Decode(msg)
		var resp protocol.RespTeamCall
		_ = rf.DecodePayload(&resp)
		if resp.Error == "" {
			t.Fatalf("expected channel error, got %+v", resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no reply within 2s")
	}
}
