package daemonrt

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// teamBridge is the daemon half of the daemon→server team-tool RPC: the MCP
// endpoint calls Call, which writes a req:team_call frame over the live WS and
// blocks until the matching resp:team_call arrives (Deliver) or the timeout
// fires. The sender is swapped on every (re)connect; pending calls are failed
// on disconnect so an agent's tool call never hangs past the session.
type teamBridge struct {
	mu      sync.Mutex
	send    func(ctx context.Context, data []byte) error // nil ⇒ disconnected
	pending map[string]chan protocol.RespTeamCall
}

func newTeamBridge() *teamBridge {
	return &teamBridge{pending: map[string]chan protocol.RespTeamCall{}}
}

// SetSender installs (fn != nil) or removes (fn == nil) the live WS writer.
func (b *teamBridge) SetSender(fn func(ctx context.Context, data []byte) error) {
	b.mu.Lock()
	b.send = fn
	b.mu.Unlock()
}

// FailAll answers every pending call with a channel error (disconnect).
func (b *teamBridge) FailAll(msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, ch := range b.pending {
		ch <- protocol.RespTeamCall{Error: msg} // buffered(1), never blocks
		delete(b.pending, id)
	}
}

// Call sends one team tool invocation and waits for its response.
func (b *teamBridge) Call(ctx context.Context, req protocol.ReqTeamCall, timeout time.Duration) protocol.RespTeamCall {
	id := uuid.NewString()
	ch := make(chan protocol.RespTeamCall, 1)

	b.mu.Lock()
	send := b.send
	if send == nil {
		b.mu.Unlock()
		return protocol.RespTeamCall{Error: "server connection is down — try again shortly"}
	}
	b.pending[id] = ch
	b.mu.Unlock()

	drop := func() {
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
	}

	frame, err := protocol.EncodeReply(protocol.TypeReqTeamCall, id, req)
	if err != nil {
		drop()
		return protocol.RespTeamCall{Error: "encode team call: " + err.Error()}
	}
	if err := send(ctx, frame); err != nil {
		drop()
		return protocol.RespTeamCall{Error: "send team call: " + err.Error()}
	}

	select {
	case resp := <-ch:
		return resp
	case <-time.After(timeout):
		drop()
		return protocol.RespTeamCall{Error: "team call timed out"}
	case <-ctx.Done():
		drop()
		return protocol.RespTeamCall{Error: "team call cancelled"}
	}
}

// Deliver routes a resp:team_call frame to its waiting Call. false ⇒ no
// waiter (stale or duplicate response).
func (b *teamBridge) Deliver(f protocol.Frame) bool {
	var resp protocol.RespTeamCall
	if err := f.DecodePayload(&resp); err != nil {
		return false
	}
	b.mu.Lock()
	ch, ok := b.pending[f.RequestID]
	delete(b.pending, f.RequestID)
	b.mu.Unlock()
	if !ok {
		return false
	}
	ch <- resp
	return true
}
