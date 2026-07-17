package daemonws

import (
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// SetOnTeamCall registers the server-side handler for daemon-initiated team
// tool calls (req:team_call). The handler's response is sent back on the same
// RequestID as resp:team_call.
func (h *Hub) SetOnTeamCall(fn func(userID string, req protocol.ReqTeamCall) protocol.RespTeamCall) {
	h.onTeamCall = fn
}

// handleTeamCallFrame decodes a daemon-initiated req:team_call and runs the
// handler on its own goroutine — a future blocking tool (ask) may take
// minutes, and the daemon read loop must keep draining frames meanwhile.
// reply is called with the encoded resp:team_call frame.
func (h *Hub) handleTeamCallFrame(userID string, f protocol.Frame, reply func([]byte)) {
	var p protocol.ReqTeamCall
	if err := f.DecodePayload(&p); err != nil || f.RequestID == "" {
		return
	}
	fn := h.onTeamCall
	go func() {
		resp := protocol.RespTeamCall{Error: "team tools unavailable"}
		if fn != nil {
			resp = fn(userID, p)
		}
		if msg, err := protocol.EncodeReply(protocol.TypeRespTeamCall, f.RequestID, resp); err == nil {
			reply(msg)
		}
	}()
}
