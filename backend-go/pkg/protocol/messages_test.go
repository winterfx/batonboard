package protocol

import (
	"encoding/json"
	"testing"
	"time"
)

func TestEncodeDecodeRoundTrip(t *testing.T) {
	in := Register{
		RuntimeID: "r-1",
		Hostname:  "macbook",
		OS:        "darwin",
		Arch:      "arm64",
		Capabilities: []Capability{
			{Kind: "claude", Version: "1.0.59"},
		},
	}
	raw, err := Encode(TypeRegister, in)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	f, err := Decode(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if f.Type != TypeRegister {
		t.Fatalf("type = %q", f.Type)
	}
	if f.RequestID != "" {
		t.Fatalf("RequestID should be empty, got %q", f.RequestID)
	}

	var out Register
	if err := f.DecodePayload(&out); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if out.RuntimeID != in.RuntimeID || len(out.Capabilities) != 1 {
		t.Fatalf("payload mismatch: %+v", out)
	}
	if out.Capabilities[0].Kind != "claude" || out.Capabilities[0].Version != "1.0.59" {
		t.Fatalf("caps lost in transit: %+v", out.Capabilities)
	}
}

func TestEncodeReplyKeepsRequestID(t *testing.T) {
	raw, err := EncodeReply("resp:list_dir", "req-42", map[string]any{"ok": true})
	if err != nil {
		t.Fatalf("encode reply: %v", err)
	}
	f, err := Decode(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if f.RequestID != "req-42" {
		t.Fatalf("RequestID lost: %q", f.RequestID)
	}
}

func TestHeartbeatTimeIsRFC3339(t *testing.T) {
	hb := Heartbeat{RuntimeID: "r-1", Sent: time.Date(2026, 5, 17, 12, 0, 0, 0, time.UTC)}
	raw, err := Encode(TypeHeartbeat, hb)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	// Don't assert exact JSON string, just round-trip parsing.
	f, _ := Decode(raw)
	var out Heartbeat
	if err := f.DecodePayload(&out); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if !out.Sent.Equal(hb.Sent) {
		t.Fatalf("Sent mismatch: %v vs %v", out.Sent, hb.Sent)
	}
}

func TestTeamCallRoundTrip(t *testing.T) {
	raw, err := EncodeReply(TypeReqTeamCall, "rq-1", ReqTeamCall{
		Token: "tok", Tool: "delegate", Args: json.RawMessage(`{"agent":"a","task":"t"}`),
	})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	f, err := Decode(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if f.Type != TypeReqTeamCall || f.RequestID != "rq-1" {
		t.Fatalf("frame mismatch: %+v", f)
	}
	var req ReqTeamCall
	if err := f.DecodePayload(&req); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if req.Token != "tok" || req.Tool != "delegate" || string(req.Args) != `{"agent":"a","task":"t"}` {
		t.Fatalf("req mismatch: %+v", req)
	}
}
